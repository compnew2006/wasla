package service

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Gateway service (PR4, spec D8): the remote-GOWA HTTP client mirroring
// Lite's gowa-client.ts, plus the tenant-owned gateway-connection
// registry (gowa_connections). The embedded device manager is the
// default connection and has no row here — see devices.go.
//
// Remote client semantics (Lite server/gowa/{transport,probe,config,
// url-validation,auth}.ts):
//   - Base URL + Basic Auth (both username and password set, else no
//     header), Accept: application/json, 15s default timeout, 16 MiB
//     JSON cap, 64 MiB asset cap.
//   - GOWA envelope {code, message, results}: 401 → GOWA_UNAUTHORIZED
//     (502), 504/520–524 → GOWA_UNREACHABLE (timed out), other non-2xx
//     → upstream status when 4xx else 502, missing/invalid envelope →
//     NOT_GOWA_SERVER (502).
//   - Probe = GET /devices (8s) + GET /app/info (6s, best-effort).
//
// Secrets mirror Lite server/db/crypto.ts: AES-256-GCM, key from
// GOWA_SETTINGS_SECRET (SHA-256) or a <dbPath>.key file (mode 0600),
// stored as "enc:v1:<iv b64>:<tag b64>:<cipher b64>". A value without
// the prefix is treated as legacy plaintext on read.

const (
	maxGowaJSONBytes        = 16 * 1024 * 1024
	maxGowaAssetBytes       = 64 * 1024 * 1024
	defaultGowaTimeout      = 15 * time.Second
	gowaProbeDevicesTimeout = 8 * time.Second
	gowaProbeInfoTimeout    = 6 * time.Second
)

// GatewayError is every gateway-registry / remote-call failure, carrying
// the HTTP status and the Lite-style error code the handler renders.
type GatewayError struct {
	Status   int
	Code     string
	Msg      string
	TimedOut bool
}

func (e *GatewayError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("lite service: gateway %s: %s", e.Code, e.Msg)
	}
	return fmt.Sprintf("lite service: gateway %s", e.Code)
}

func gatewayError(status int, code, msg string) *GatewayError {
	return &GatewayError{Status: status, Code: code, Msg: msg}
}

// --- URL validation (mirrors Lite server/gowa/url-validation.ts) ---

var blockedMetadataHosts = map[string]bool{
	"metadata.google.internal": true,
	"metadata.goog":            true,
	"metadata.azure.internal":  true,
	"100.100.100.200":          true,
	"fd00:ec2::254":            true,
}

func cleanHost(hostname string) string {
	// Trailing dot included: "localhost." is the same host as
	// "localhost" to a resolver and must not slip the textual checks.
	return strings.TrimSuffix(strings.ToLower(strings.Trim(hostname, "[]")), ".")
}

func isMetadataOrLinkLocalHost(hostname string) bool {
	clean := cleanHost(hostname)
	if clean == "" || blockedMetadataHosts[clean] {
		return true
	}
	normalized := strings.TrimPrefix(clean, "::ffff:")
	if ip := net.ParseIP(normalized); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			if ip4[0] == 0 || (ip4[0] == 169 && ip4[1] == 254) {
				return true
			}
			return false
		}
		if normalized == "::" ||
			strings.HasPrefix(normalized, "fe8") || strings.HasPrefix(normalized, "fe9") ||
			strings.HasPrefix(normalized, "fea") || strings.HasPrefix(normalized, "feb") {
			return true
		}
		return false
	}
	// Not an IP literal: a DNS hostname. Lite returns false here — only
	// IP literals can be metadata/link-local; a hostname is judged by
	// the private-host rules in ValidateGowaURL (fix round 1, C1).
	return false
}

func isPrivateIPAddress(ipStr string) bool {
	normalized := strings.TrimPrefix(strings.ToLower(ipStr), "::ffff:")
	ip := net.ParseIP(normalized)
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		a, b := ip4[0], ip4[1]
		switch {
		case a == 0, a == 10, a == 127:
			return true
		case a == 169 && b == 254:
			return true
		case a == 172 && b >= 16 && b <= 31:
			return true
		case a == 192 && b == 168:
			return true
		case a == 100 && b >= 64 && b <= 127: // CGNAT
			return true
		case a >= 224:
			return true
		}
		return false
	}
	lower := strings.ToLower(normalized)
	switch {
	case lower == "::" || lower == "::1":
		return true
	case strings.HasPrefix(lower, "fc") || strings.HasPrefix(lower, "fd"):
		return true // ULA
	case strings.HasPrefix(lower, "fe8") || strings.HasPrefix(lower, "fe9") ||
		strings.HasPrefix(lower, "fea") || strings.HasPrefix(lower, "feb"):
		return true // link-local
	case strings.HasPrefix(lower, "ff"):
		return true // multicast
	}
	return false
}

// gowaURLAllowlist is the operator allowlist for private/loopback
// gateway targets: GOWA_URL_ALLOWLIST holds comma-separated literal
// IPs (normalized, so ::ffff:127.0.0.1 and 127.0.0.1 are one entry).
// Hostname entries are reported separately and never admit anything —
// a name may resolve differently over DNS than when it was written.
func gowaURLAllowlist() (ips map[string]bool, names []string) {
	ips = map[string]bool{}
	for _, part := range strings.Split(os.Getenv("GOWA_URL_ALLOWLIST"), ",") {
		entry := cleanHost(strings.TrimSpace(part))
		if entry == "" {
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			ips[ip.String()] = true
		} else {
			names = append(names, entry)
		}
	}
	return ips, names
}

// gatewayAllowPrivate is the operator's blanket opt-out
// (BLOCK_PRIVATE_GOWA_URL=false): every private/loopback gateway
// target is admitted. It never admits metadata/link-local targets.
func gatewayAllowPrivate() bool {
	return os.Getenv("BLOCK_PRIVATE_GOWA_URL") == "false"
}

// isAlwaysBlockedGatewayIP reports addresses no gateway may ever dial,
// allowlist and blanket opt-out included: metadata, link-local,
// unspecified and multicast.
func isAlwaysBlockedGatewayIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		blockedMetadataHosts[ip.String()] {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return true // 0.0.0.0/8 ("this host")
	}
	return false
}

// gatewayIPAllowed is the dial-time SSRF policy for one resolved IP:
// public addresses pass; private/loopback addresses pass only when
// the operator allowlisted that literal IP (GOWA_URL_ALLOWLIST) or
// opted out wholesale (BLOCK_PRIVATE_GOWA_URL=false).
func gatewayIPAllowed(ip net.IP) bool {
	if isAlwaysBlockedGatewayIP(ip) {
		return false
	}
	if isPublicIP(ip) && !isPrivateIPAddress(ip.String()) {
		return true
	}
	if gatewayAllowPrivate() {
		return true
	}
	allowIPs, _ := gowaURLAllowlist()
	return allowIPs[ip.String()]
}

// gatewayLookupIP resolves a gateway hostname for the dial guard.
// A var so tests can pin hostname→private/public answers.
var gatewayLookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

// gatewayDialContext is the SSRF dial guard on every gateway HTTP
// client, mirroring FetchPublicImage (inbox.go): resolve the host,
// reject when ANY answer is a blocked address (a mixed public+private
// answer is DNS rebinding round-robin), then dial a validated IP
// directly so no second lookup can swap the answer. TLS ServerName
// and the Host header still come from the URL, not the dialed IP.
func gatewayDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := gatewayLookupIP(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("lite service: gateway host did not resolve")
	}
	for _, ip := range ips {
		if !gatewayIPAllowed(ip) {
			return nil, fmt.Errorf("lite service: gateway host resolves to a blocked address")
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// gatewayTransport is the shared transport for both gateway clients:
// direct dials only through the SSRF guard. Proxy is disabled on
// purpose — through a proxy the guard would vet the proxy's address
// while the proxy resolved (and could reach) a private target
// unchecked. Keep-alives are disabled so the guard re-vets every
// request: a pooled connection would keep reaching an address after
// its allowlist entry is removed or its DNS answer turns private.
func gatewayTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = gatewayDialContext
	transport.ForceAttemptHTTP2 = true
	transport.DisableKeepAlives = true
	return transport
}

// ValidateGowaURL validates a gateway base URL: http/https only,
// metadata/link-local hosts always blocked, and private/loopback
// hosts — loopback included, no built-in exception — blocked unless
// the operator allowlisted the literal IP in GOWA_URL_ALLOWLIST or
// opted out with BLOCK_PRIVATE_GOWA_URL=false. A public hostname
// passes textually here; what it resolves to is enforced at dial
// time by gatewayDialContext. It returns the trimmed URL with
// trailing slashes removed.
func ValidateGowaURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", gatewayError(400, "INVALID_GOWA_URL", "gowa server URL is required")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", gatewayError(400, "INVALID_GOWA_URL", "invalid gowa server URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", gatewayError(400, "INVALID_GOWA_URL", "URL must start with http:// or https://")
	}
	hostname := cleanHost(parsed.Hostname())
	if isMetadataOrLinkLocalHost(hostname) {
		return "", gatewayError(400, "INVALID_GOWA_URL", "server address is not allowed")
	}
	if !gatewayAllowPrivate() {
		allowIPs, allowNames := gowaURLAllowlist()
		admitted := false
		if ip := net.ParseIP(hostname); ip != nil && allowIPs[ip.String()] {
			admitted = true
		}
		if !admitted {
			for _, name := range allowNames {
				if name == hostname {
					return "", gatewayError(400, "INVALID_GOWA_URL",
						"GOWA_URL_ALLOWLIST accepts literal IPs only — hostnames are not allowed because they may resolve differently over DNS")
				}
			}
			if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") ||
				strings.HasSuffix(hostname, ".local") ||
				strings.HasSuffix(hostname, ".internal") ||
				(net.ParseIP(hostname) != nil && isPrivateIPAddress(hostname)) {
				return "", gatewayError(400, "INVALID_GOWA_URL", "private network addresses are not allowed in this mode")
			}
		}
	}
	return trimmed, nil
}

// --- Secret encryption (mirrors Lite server/db/crypto.ts) ---

const settingsEncPrefix = "enc:v1:"

// settingsEncryptionKey resolves the AES key for stored secrets
// (L-04): GOWA_SETTINGS_SECRET when set, else the <dbPath>.key file.
// An existing key file is read-only — a corrupt one is a loud error
// naming the path, never overwritten. A missing key file is generated
// (0600) only when secretsExist reports no enc:v1: rows; generating
// one over existing encrypted secrets would orphan them forever, so
// that case errors instead and writes nothing. Generation publishes
// atomically (temp file + hard link, no overwrite) so a concurrent
// reader never sees a partial key, and a dangling symlink at the key
// path is an explicit error, never a retry loop.
func settingsEncryptionKey(keyPath string, secretsExist func() (bool, error)) ([]byte, error) {
	if envSecret := strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")); envSecret != "" {
		sum := sha256.Sum256([]byte(envSecret))
		return sum[:], nil
	}
	if keyPath == "" {
		// No DB path (tests that never persist secrets): an ephemeral key.
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		return key, nil
	}
	key, found, err := readSettingsKeyFile(keyPath)
	if err != nil {
		return nil, err
	}
	if found {
		return key, nil
	}
	if secretsExist != nil {
		exist, err := secretsExist()
		if err != nil {
			return nil, err
		}
		if exist {
			return nil, fmt.Errorf("lite service: settings key file %s is missing but the database holds "+
				"encrypted gateway secrets (enc:v1:); restore the .key file that belongs to this "+
				"database (backups carry it as <backup>.bak.db.key) or set GOWA_SETTINGS_SECRET to "+
				"the original secret — refusing to generate a new key that could not decrypt them", keyPath)
		}
	}
	generated := make([]byte, 32)
	if _, err := rand.Read(generated); err != nil {
		return nil, err
	}
	dir := filepath.Dir(keyPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Publish atomically: write+sync a 0600 temp file in the same
	// directory, then hard-link it onto the key path. Link never
	// overwrites, so a key that appeared concurrently wins whole —
	// no reader can observe a partially written key file.
	tmp, err := os.CreateTemp(dir, ".key-tmp-*")
	if err != nil {
		return nil, fmt.Errorf("lite service: create settings key file %s: %w", keyPath, err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("lite service: chmod settings key file %s: %w", keyPath, err)
	}
	if _, err := tmp.WriteString(hex.EncodeToString(generated)); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("lite service: write settings key file %s: %w", keyPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("lite service: write settings key file %s: %w", keyPath, err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("lite service: write settings key file %s: %w", keyPath, err)
	}
	if err := os.Link(tmpPath, keyPath); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("lite service: create settings key file %s: %w", keyPath, err)
		}
		// Lost the race: re-read the winner's key exactly once
		// (bounded — no recursion). A re-read ENOENT means the path
		// is a dangling symlink, which readSettingsKeyFile reports
		// as an explicit error naming the path.
		key, found, err := readSettingsKeyFile(keyPath)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("lite service: settings key file %s vanished while it was being "+
				"created; refusing to guess — check the path and retry", keyPath)
		}
		return key, nil
	}
	return generated, nil
}

// readSettingsKeyFile reads and validates an existing key file,
// tightening a regular file to 0600 (encrypt/generation paths;
// store open also tightens at startup). See
// readSettingsKeyFileMode for the read-only variant.
func readSettingsKeyFile(keyPath string) (key []byte, found bool, err error) {
	return readSettingsKeyFileMode(keyPath, true)
}

// readSettingsKeyFileMode reads and validates an existing key
// file. found=false means the path genuinely does not exist. A
// dangling symlink (Lstat sees it, ReadFile gets ENOENT) and a
// corrupt file are explicit errors naming the path. With
// tighten=true the file is chmodded to 0600 only when it is a
// regular file — a symlink's target is never chmodded through
// the link. With tighten=false the read is strictly read-only:
// no chmod, no write of any kind (round 7 — resolving a remote
// gateway for a Blast preview/create must not mutate the local
// key file, so an authorization refusal later in that request
// is zero-write for the WHOLE request, key file included).
func readSettingsKeyFileMode(keyPath string, tighten bool) (key []byte, found bool, err error) {
	raw, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		// Distinguish a dangling symlink from a key published
		// concurrently between ReadFile and Lstat (the intermittent
		// TestSettingsEncryptionKeyConcurrentGeneration failure on
		// main merges 8fbfc4f/0804f57): only a SYMLINK whose target
		// is missing is the dangling case; a regular file that just
		// appeared is re-read once.
		info, lerr := os.Lstat(keyPath)
		if lerr != nil {
			return nil, false, nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("lite service: settings key file %s is a dangling symlink "+
				"(its target does not exist); restore the original key file from backup or remove "+
				"the symlink — stored gateway secrets cannot be decrypted without the original key", keyPath)
		}
		raw, err = os.ReadFile(keyPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
	}
	if err != nil {
		return nil, false, fmt.Errorf("lite service: read settings key file %s: %w", keyPath, err)
	}
	buf, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
	if derr != nil || len(buf) != 32 {
		return nil, false, fmt.Errorf("lite service: settings key file %s is corrupt (want 64 hex chars); "+
			"restore the original key file from backup — it will not be overwritten, "+
			"and stored gateway secrets cannot be decrypted without it", keyPath)
	}
	if tighten {
		if info, lerr := os.Lstat(keyPath); lerr == nil && info.Mode().IsRegular() {
			if err := os.Chmod(keyPath, 0o600); err != nil {
				return nil, false, fmt.Errorf("lite service: chmod settings key file %s: %w", keyPath, err)
			}
		}
	}
	return buf, true, nil
}

// settingsDecryptionKey resolves the AES key for decrypting
// stored secrets READ-ONLY (round 7): env secret, else the
// existing <dbPath>.key file read without chmod and never
// generated. A missing key file is the same loud L-04 error as
// before (the enc:v1: value proves secrets exist) and writes
// nothing — so remote-gateway resolution inside a Blast
// preview/create/replay request performs zero local writes,
// including key-file permissions.
func settingsDecryptionKey(keyPath string) ([]byte, error) {
	if envSecret := strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")); envSecret != "" {
		sum := sha256.Sum256([]byte(envSecret))
		return sum[:], nil
	}
	if keyPath == "" {
		return nil, errors.New("lite service: no settings key path configured; stored gateway secrets cannot be decrypted")
	}
	key, found, err := readSettingsKeyFileMode(keyPath, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("lite service: settings key file %s is missing but the database holds "+
			"encrypted gateway secrets (enc:v1:); restore the .key file that belongs to this "+
			"database (backups carry it as <backup>.bak.db.key) or set GOWA_SETTINGS_SECRET to "+
			"the original secret — refusing to generate a new key that could not decrypt them", keyPath)
	}
	return key, nil
}

func encryptSecret(plain, keyPath string, secretsExist func() (bool, error)) (string, error) {
	if plain == "" {
		return "", nil
	}
	if strings.HasPrefix(plain, settingsEncPrefix) {
		return plain, nil
	}
	key, err := settingsEncryptionKey(keyPath, secretsExist)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, iv, []byte(plain), nil)
	tag := sealed[len(sealed)-gcm.Overhead():]
	ciphertext := sealed[:len(sealed)-gcm.Overhead()]
	return settingsEncPrefix +
		base64.StdEncoding.EncodeToString(iv) + ":" +
		base64.StdEncoding.EncodeToString(tag) + ":" +
		base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decryptSecret(stored, keyPath string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if !strings.HasPrefix(stored, settingsEncPrefix) {
		return stored, nil // legacy plaintext, like Lite's wasPlaintext path
	}
	parts := strings.SplitN(strings.TrimPrefix(stored, settingsEncPrefix), ":", 3)
	if len(parts) != 3 {
		return "", errors.New("lite service: malformed encrypted secret (enc:v1: value is not iv:tag:ciphertext)")
	}
	iv, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		return "", fmt.Errorf("lite service: malformed encrypted secret: %w", err)
	}
	tag, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("lite service: malformed encrypted secret: %w", err)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return "", fmt.Errorf("lite service: malformed encrypted secret: %w", err)
	}
	// The stored enc:v1: value itself proves encrypted secrets exist:
	// a missing key file must error, never regenerate (L-04).
	// Read-only resolution (round 7): decrypting never chmods or
	// creates the local key file.
	key, err := settingsDecryptionKey(keyPath)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	sealed := append(append([]byte{}, ciphertext...), tag...)
	plain, err := gcm.Open(nil, iv, sealed, nil)
	if err != nil {
		// Loud and explicit (L-04): a rotated GOWA_SETTINGS_SECRET or a
		// wrong key file must never surface as an empty/wrong password.
		if strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")) != "" {
			return "", fmt.Errorf("lite service: cannot decrypt stored gateway secret: "+
				"GOWA_SETTINGS_SECRET does not match the secret the stored enc:v1: values were "+
				"encrypted with — restore the original GOWA_SETTINGS_SECRET (changing it does "+
				"not re-encrypt stored secrets): %w", err)
		}
		return "", fmt.Errorf("lite service: cannot decrypt stored gateway secret: "+
			"settings key file %s does not match the key the stored enc:v1: values were "+
			"encrypted with — restore the .key file that belongs to this database: %w", keyPath, err)
	}
	return string(plain), nil
}

// --- Remote GOWA client ---

// GowaConfig is the per-connection remote gateway config: base URL plus
// Basic Auth credentials (both empty = no Authorization header).
type GowaConfig struct {
	URL      string
	Username string
	Password string
}

// GowaDevice mirrors Lite's GowaDevice (server/gowa/types.ts).
type GowaDevice struct {
	ID          string `json:"id"`
	PhoneNumber string `json:"phone_number,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	State       string `json:"state"`
	JID         string `json:"jid,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// gowaDeviceList decodes GET /devices results in either gateway
// shape: v10 wraps the list in pagination.Page {data, pagination}
// (limit=0 by default, so data still carries every device), while a
// v9 remote gateway returns the bare array. Dual-shape like the
// webhook/chats paths, so a v9 gateway stays connectable.
type gowaDeviceList []GowaDevice

func (l *gowaDeviceList) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		var page pagination.Page[GowaDevice]
		if err := json.Unmarshal(data, &page); err != nil {
			return err
		}
		*l = page.Data
		return nil
	}
	var devices []GowaDevice
	if err := json.Unmarshal(data, &devices); err != nil {
		return err
	}
	*l = devices
	return nil
}

// GowaAppInfo mirrors Lite's GowaAppInfo.
type GowaAppInfo struct {
	Version      string `json:"version"`
	OS           string `json:"os"`
	BasePath     string `json:"base_path"`
	MaxFileSize  int64  `json:"max_file_size"`
	MaxVideoSize int64  `json:"max_video_size"`
	MaxImageSize int64  `json:"max_image_size"`
}

// GowaLoginQR mirrors Lite's GowaLoginQr.
type GowaLoginQR struct {
	DeviceID   string `json:"device_id"`
	QRLink     string `json:"qr_link"`
	QRDuration int64  `json:"qr_duration"`
}

// GowaPairCode mirrors Lite's GowaPairCode.
type GowaPairCode struct {
	DeviceID string `json:"device_id"`
	PairCode string `json:"pair_code"`
}

// GowaDeviceStatus mirrors Lite's GowaDeviceStatus.
type GowaDeviceStatus struct {
	DeviceID    string `json:"device_id"`
	IsConnected bool   `json:"is_connected"`
	IsLoggedIn  bool   `json:"is_logged_in"`
	IsBusiness  bool   `json:"is_business"`
}

// ProbeResult mirrors Lite's probeGowa result.
type ProbeResult struct {
	OK           bool         `json:"ok"`
	DevicesCount int          `json:"devicesCount"`
	Info         *GowaAppInfo `json:"info,omitempty"`
	Error        string       `json:"error,omitempty"`
	Code         string       `json:"code,omitempty"`
}

type gowaEnvelope struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Results json.RawMessage `json:"results"`
}

// GowaClient is one remote GOWA gateway: base URL + Basic Auth, mirroring
// Lite's gowaFetch transport (server/gowa/transport.ts).
type GowaClient struct {
	baseURL  string
	username string
	password string
	http     *http.Client
	// httpNoRedirect is the FetchBinary client: Lite's gowaFetchBinary
	// passes redirect: 'error', so a gateway-controlled redirect to a
	// metadata/internal URL is never followed (fix round 1, I3).
	httpNoRedirect *http.Client
}

// sameGatewayOrigin reports whether two URLs share scheme, host and
// effective port. Host comparison is case-insensitive and ignores a
// trailing dot / IPv6 brackets; an omitted port means the scheme
// default, so https://gw.example and https://gw.example:443 are the
// same origin while a port-only change is not.
func sameGatewayOrigin(a, b *url.URL) bool {
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	if cleanHost(a.Hostname()) != cleanHost(b.Hostname()) {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return port(a) == port(b)
}

// NewGowaClient validates the base URL (ValidateGowaURL) and builds a
// client for it. Both clients dial through the SSRF guard
// (gatewayTransport); the JSON client additionally requires every
// redirect to stay on the original origin (scheme + host + port) and
// re-validates the target against ValidateGowaURL. Same-origin is
// the load-bearing rule: ValidateGowaURL alone admits any public
// target and any allowlisted IP on ANY port, so a gateway could
// redirect to a different service on the same host (port-only
// change) or another public origin — and Go keeps the Authorization
// header on a same-host redirect, leaking the gateway credentials
// to that other service. The dial guard independently vets what
// the redirect host resolves to.
func NewGowaClient(cfg GowaConfig) (*GowaClient, error) {
	base, err := ValidateGowaURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	transport := gatewayTransport()
	return &GowaClient{
		baseURL:  base,
		username: strings.TrimSpace(cfg.Username),
		password: cfg.Password,
		http: &http.Client{
			Timeout:   defaultGowaTimeout,
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("lite service: too many gateway redirects")
				}
				if req.URL.User != nil || !sameGatewayOrigin(req.URL, via[0].URL) {
					return errors.New("lite service: gateway redirect to a different origin is not allowed")
				}
				if _, err := ValidateGowaURL(req.URL.String()); err != nil {
					return err
				}
				return nil
			},
		},
		httpNoRedirect: &http.Client{
			Timeout:   20 * time.Second,
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *GowaClient) authHeader() string {
	if c.username == "" || c.password == "" {
		return ""
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.username+":"+c.password))
}

func (c *GowaClient) buildURL(path string, query map[string]string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return "", gatewayError(502, "GOWA_UNREACHABLE", "invalid gateway URL")
	}
	if len(query) > 0 {
		q := u.Query()
		for k, v := range query {
			if v != "" {
				q.Set(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func (c *GowaClient) doFetch(ctx context.Context, method, path string, query map[string]string, body any, timeout time.Duration, maxBytes int64, deviceID string) (int, []byte, http.Header, error) {
	target, err := c.buildURL(path, query)
	if err != nil {
		return 0, nil, nil, err
	}
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, target, bodyReader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if auth := c.authHeader(); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	// Device-scoped remote calls (PR5 inbox reads): GOWA's device
	// middleware resolves the device from this header (Lite's gowaFetch
	// deviceId option).
	if deviceID != "" {
		req.Header.Set("X-Device-Id", deviceID)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// TimedOut must read reqCtx (the per-request timeout), not
		// the parent ctx: the internal deadline firing left
		// TimedOut false, so a send that may already have reached
		// the gateway was classified 'failed' and auto-resent.
		return 0, nil, nil, &GatewayError{Status: 502, Code: "GOWA_UNREACHABLE",
			Msg: "could not reach the gowa server", TimedOut: reqCtx.Err() == context.DeadlineExceeded}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > maxBytes {
		return 0, nil, nil, gatewayError(502, "GOWA_RESPONSE_TOO_LARGE", "gowa server response exceeds the allowed size")
	}
	limited := io.LimitReader(resp.Body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return 0, nil, nil, gatewayError(502, "GOWA_UNREACHABLE", "could not read the gowa server response")
	}
	if int64(len(data)) > maxBytes {
		return 0, nil, nil, gatewayError(502, "GOWA_RESPONSE_TOO_LARGE", "gowa server response exceeds the allowed size")
	}
	return resp.StatusCode, data, resp.Header, nil
}

// Fetch performs a JSON request against the remote gateway and decodes
// the GOWA envelope's results into out (when non-nil).
func (c *GowaClient) Fetch(ctx context.Context, method, path string, query map[string]string, body any, out any) error {
	return c.fetchWithTimeout(ctx, method, path, query, body, out, defaultGowaTimeout)
}

// FetchForDevice is Fetch for a device-scoped remote call: GOWA's
// device middleware resolves the device from the X-Device-Id header
// (Lite's gowaFetch deviceId option; PR5 inbox reads — /chats,
// /chat/:jid/messages, /message/:id/download, /user/avatar — are all
// device-scoped this way).
func (c *GowaClient) FetchForDevice(ctx context.Context, method, path string, query map[string]string, body any, out any, deviceID string) error {
	return c.fetchWithTimeoutAndDevice(ctx, method, path, query, body, out, defaultGowaTimeout, deviceID)
}

func (c *GowaClient) fetchWithTimeout(ctx context.Context, method, path string, query map[string]string, body any, out any, timeout time.Duration) error {
	return c.fetchWithTimeoutAndDevice(ctx, method, path, query, body, out, timeout, "")
}

// FetchRawForDevice fetches one device-scoped remote path and returns
// the raw body (content type + bytes) instead of decoding a GOWA
// envelope: the participants CSV export (PR11) is streamed by GOWA
// as text/csv, not an envelope. A non-2xx status is reported through
// the envelope decoder, like FetchForDevice.
func (c *GowaClient) FetchRawForDevice(ctx context.Context, method, path string, query map[string]string, deviceID string) (string, []byte, error) {
	status, data, header, err := c.doFetch(ctx, method, path, query, nil, defaultGowaTimeout, maxGowaJSONBytes, deviceID)
	if err != nil {
		return "", nil, err
	}
	if !isSuccess(status) {
		return "", nil, decodeGowaEnvelope(status, data, nil)
	}
	return header.Get("Content-Type"), data, nil
}

// fetchWithTimeoutAndDevice is the shared JSON fetch: doFetch plus the
// GOWA envelope parsing. deviceID, when non-empty, is sent as the
// X-Device-Id header (Lite's gowaFetch deviceId option).
func (c *GowaClient) fetchWithTimeoutAndDevice(ctx context.Context, method, path string, query map[string]string, body any, out any, timeout time.Duration, deviceID string) error {
	status, data, _, err := c.doFetch(ctx, method, path, query, body, timeout, maxGowaJSONBytes, deviceID)
	if err != nil {
		return err
	}
	return decodeGowaEnvelope(status, data, out)
}

// decodeGowaEnvelope validates one GOWA envelope response (status +
// body) and decodes its results into out. Shared by the JSON fetch
// and the multipart post.
func decodeGowaEnvelope(status int, data []byte, out any) error {
	var env gowaEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Code == "" {
		// A body that is not a GOWA envelope at all — but only when the
		// server answered at all; HTTP errors below take precedence.
		if status == http.StatusUnauthorized {
			return gatewayError(502, "GOWA_UNAUTHORIZED", "invalid gowa server credentials")
		}
		if !isSuccess(status) {
			return gatewayError(httpStatusForUpstream(status), "GOWA_HTTP_ERROR",
				fmt.Sprintf("gowa server answered with status %d", status))
		}
		return gatewayError(502, "NOT_GOWA_SERVER", "the target server did not return a compatible gowa response")
	}
	if status == http.StatusUnauthorized {
		return gatewayError(502, "GOWA_UNAUTHORIZED", firstNonEmpty(env.Message, "invalid gowa server credentials"))
	}
	if status == http.StatusGatewayTimeout || (status >= 520 && status <= 524) {
		return &GatewayError{Status: 502, Code: "GOWA_UNREACHABLE", Msg: "the gowa server timed out", TimedOut: true}
	}
	if !isSuccess(status) {
		return gatewayError(httpStatusForUpstream(status), firstNonEmpty(env.Code, "GOWA_HTTP_ERROR"),
			firstNonEmpty(env.Message, fmt.Sprintf("gowa server answered with status %d", status)))
	}
	if env.Code != "SUCCESS" {
		// S7: a 2xx carrying an error envelope ({code:"ERROR",
		// results:null}) is a failure, not an empty success — the
		// probe used to report ok:true with zero devices for it.
		// GOWA's success envelope code is always SUCCESS.
		return gatewayError(502, env.Code,
			firstNonEmpty(env.Message, "gowa server returned an error"))
	}
	if out != nil && len(env.Results) > 0 {
		if err := json.Unmarshal(env.Results, out); err != nil {
			return gatewayError(502, "NOT_GOWA_SERVER", "gowa server response could not be decoded")
		}
	}
	return nil
}

// mediaGowaTimeout is Lite's 45s gateway timeout for media sends.
const mediaGowaTimeout = 45 * time.Second

// PostMultipartForDevice posts one multipart file field plus string
// fields to the remote gateway (media sends) and decodes the GOWA
// envelope's results into out. The file is streamed from its
// FileHeader; the 20 MiB cap is enforced by the caller.
func (c *GowaClient) PostMultipartForDevice(ctx context.Context, path, field string, file *multipart.FileHeader, fields map[string]string, out any, deviceID string) error {
	multi := make(map[string][]string, len(fields))
	for k, v := range fields {
		multi[k] = []string{v}
	}
	return c.PostMultipartMultiForDevice(ctx, path, field, file, multi, out, deviceID)
}

// PostMultipartMultiForDevice is PostMultipartForDevice with
// multi-value fields (PR7: a scheduled media send may carry repeated
// `weekdays` values, which a map[string]string cannot express).
func (c *GowaClient) PostMultipartMultiForDevice(ctx context.Context, path, field string, file *multipart.FileHeader, fields map[string][]string, out any, deviceID string) error {
	target, err := c.buildURL(path, nil)
	if err != nil {
		return err
	}
	src, err := file.Open()
	if err != nil {
		return gatewayError(400, "INVALID_UPLOAD", "could not read the uploaded file")
	}
	defer func() { _ = src.Close() }()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, values := range fields {
		for _, v := range values {
			if err := mw.WriteField(k, v); err != nil {
				return gatewayError(400, "INVALID_UPLOAD", "could not encode the upload fields")
			}
		}
	}
	// Preserve the final MIME (bound in the idempotency
	// fingerprint) instead of CreateFormFile's octet-stream.
	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name=%q; filename=%q`, field, file.Filename))
	if ct := file.Header.Get("Content-Type"); ct != "" {
		partHeader.Set("Content-Type", ct)
	}
	fw, err := mw.CreatePart(partHeader)
	if err != nil {
		return gatewayError(400, "INVALID_UPLOAD", "could not encode the uploaded file")
	}
	if _, err := io.Copy(fw, src); err != nil {
		return gatewayError(400, "INVALID_UPLOAD", "could not read the uploaded file")
	}
	if err := mw.Close(); err != nil {
		return gatewayError(400, "INVALID_UPLOAD", "could not encode the upload")
	}
	reqCtx, cancel := context.WithTimeout(ctx, mediaGowaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	if auth := c.authHeader(); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if deviceID != "" {
		req.Header.Set("X-Device-Id", deviceID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &GatewayError{Status: 502, Code: "GOWA_UNREACHABLE",
			Msg: "could not reach the gowa server", TimedOut: reqCtx.Err() == context.DeadlineExceeded}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGowaJSONBytes+1))
	if err != nil {
		return gatewayError(502, "GOWA_UNREACHABLE", "could not read the gowa server response")
	}
	if int64(len(data)) > maxGowaJSONBytes {
		return gatewayError(502, "GOWA_RESPONSE_TOO_LARGE", "gowa server response exceeds the allowed size")
	}
	return decodeGowaEnvelope(resp.StatusCode, data, out)
}

func isSuccess(status int) bool { return status >= 200 && status < 300 }

func httpStatusForUpstream(status int) int {
	if status >= 400 && status < 500 {
		return status
	}
	return 502
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// FetchBinary fetches a raw asset (e.g. a QR image) from the remote
// gateway. The URL must stay on the connection's origin (mirrors Lite's
// gowaFetchBinary origin check).
func (c *GowaClient) FetchBinary(ctx context.Context, rawURL string) (string, []byte, error) {
	return c.fetchBinary(ctx, rawURL, "")
}

// FetchBinaryForDevice is FetchBinary with the X-Device-Id header (the
// device-scoped asset fetch Lite's gowaFetchBinary performs for remote
// media bytes).
func (c *GowaClient) FetchBinaryForDevice(ctx context.Context, rawURL, deviceID string) (string, []byte, error) {
	return c.fetchBinary(ctx, rawURL, deviceID)
}

func (c *GowaClient) fetchBinary(ctx context.Context, rawURL, deviceID string) (string, []byte, error) {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return "", nil, gatewayError(400, "INVALID_ASSET_PATH", "asset path is empty")
	}
	base, err := url.Parse(c.baseURL)
	if err != nil {
		return "", nil, gatewayError(502, "GOWA_UNREACHABLE", "invalid gateway URL")
	}
	var target *url.URL
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		target, err = url.Parse(raw)
		if err != nil {
			return "", nil, gatewayError(400, "INVALID_ASSET_PATH", "invalid asset URL")
		}
		if target.Scheme+"://"+target.Host != base.Scheme+"://"+base.Host {
			return "", nil, gatewayError(400, "INVALID_ASSET_PATH", "asset URL is outside the gowa server origin")
		}
	} else {
		if strings.HasPrefix(raw, "//") || strings.Contains(raw, "..") {
			return "", nil, gatewayError(400, "INVALID_ASSET_PATH", "invalid asset path")
		}
		if !strings.HasPrefix(raw, "/") {
			raw = "/" + raw
		}
		target, err = url.Parse(c.baseURL + raw)
		if err != nil {
			return "", nil, gatewayError(400, "INVALID_ASSET_PATH", "invalid asset path")
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", nil, err
	}
	if auth := c.authHeader(); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if deviceID != "" {
		req.Header.Set("X-Device-Id", deviceID)
	}
	// Never follow redirects (Lite: redirect: 'error'): a 3xx is
	// returned as-is and rejected below as a non-2xx, so a
	// gateway-controlled redirect to a metadata/internal URL is never
	// fetched (fix round 1, I3).
	resp, err := c.httpNoRedirect.Do(req)
	if err != nil {
		return "", nil, gatewayError(502, "GOWA_UNREACHABLE", "could not reach the gowa server")
	}
	defer func() { _ = resp.Body.Close() }()
	if !isSuccess(resp.StatusCode) {
		return "", nil, gatewayError(httpStatusForUpstream(resp.StatusCode), "GOWA_ASSET_ERROR",
			fmt.Sprintf("gowa server answered with status %d", resp.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGowaAssetBytes+1))
	if err != nil {
		return "", nil, gatewayError(502, "GOWA_UNREACHABLE", "could not read the gowa server response")
	}
	if int64(len(data)) > maxGowaAssetBytes {
		return "", nil, gatewayError(502, "GOWA_RESPONSE_TOO_LARGE", "gowa server response exceeds the allowed size")
	}
	return resp.Header.Get("Content-Type"), data, nil
}

// Probe mirrors Lite's probeGowa: GET /devices (8s) + GET /app/info
// (6s, best-effort). It never returns an error — failures are in the result.
func (c *GowaClient) Probe(ctx context.Context) ProbeResult {
	var devices gowaDeviceList
	if err := c.fetchWithTimeout(ctx, http.MethodGet, "/devices", nil, nil, &devices, gowaProbeDevicesTimeout); err != nil {
		if gwErr, ok := err.(*GatewayError); ok {
			return ProbeResult{OK: false, DevicesCount: 0, Error: gwErr.Msg, Code: gwErr.Code}
		}
		return ProbeResult{OK: false, DevicesCount: 0, Error: err.Error(), Code: "UNKNOWN"}
	}
	result := ProbeResult{OK: true, DevicesCount: len(devices)}
	var info GowaAppInfo
	if err := c.fetchWithTimeout(ctx, http.MethodGet, "/app/info", nil, nil, &info, gowaProbeInfoTimeout); err == nil {
		result.Info = &info
	}
	return result
}

// Device calls against the remote gateway (GOWA REST device surface).
func (c *GowaClient) ListDevices(ctx context.Context) ([]GowaDevice, error) {
	var devices gowaDeviceList
	if err := c.Fetch(ctx, http.MethodGet, "/devices", nil, nil, &devices); err != nil {
		return nil, err
	}
	if devices == nil {
		devices = gowaDeviceList{}
	}
	return []GowaDevice(devices), nil
}

func (c *GowaClient) CreateDevice(ctx context.Context, deviceID string) (*GowaDevice, error) {
	var body map[string]string
	if deviceID != "" {
		body = map[string]string{"device_id": deviceID}
	}
	var dev GowaDevice
	if err := c.Fetch(ctx, http.MethodPost, "/devices", nil, body, &dev); err != nil {
		return nil, err
	}
	return &dev, nil
}

func (c *GowaClient) DeleteDevice(ctx context.Context, deviceID string) error {
	return c.Fetch(ctx, http.MethodDelete, "/devices/"+url.PathEscape(deviceID), nil, nil, nil)
}

func (c *GowaClient) LoginQR(ctx context.Context, deviceID string) (*GowaLoginQR, error) {
	var qr GowaLoginQR
	if err := c.Fetch(ctx, http.MethodGet, "/devices/"+url.PathEscape(deviceID)+"/login", nil, nil, &qr); err != nil {
		return nil, err
	}
	return &qr, nil
}

func (c *GowaClient) LoginCode(ctx context.Context, deviceID, phone string) (*GowaPairCode, error) {
	var code GowaPairCode
	if err := c.Fetch(ctx, http.MethodPost, "/devices/"+url.PathEscape(deviceID)+"/login/code",
		map[string]string{"phone": phone}, nil, &code); err != nil {
		return nil, err
	}
	return &code, nil
}

func (c *GowaClient) Logout(ctx context.Context, deviceID string) error {
	return c.Fetch(ctx, http.MethodPost, "/devices/"+url.PathEscape(deviceID)+"/logout", nil, nil, nil)
}

func (c *GowaClient) Reconnect(ctx context.Context, deviceID string) error {
	return c.Fetch(ctx, http.MethodPost, "/devices/"+url.PathEscape(deviceID)+"/reconnect", nil, nil, nil)
}

func (c *GowaClient) Status(ctx context.Context, deviceID string) (*GowaDeviceStatus, error) {
	var status GowaDeviceStatus
	if err := c.Fetch(ctx, http.MethodGet, "/devices/"+url.PathEscape(deviceID)+"/status", nil, nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// --- Gateway connection registry service ---

// GatewayConnectionInput is the create payload (Lite
// createGatewayConnectionSchema). Enabled defaults to true when the
// handler leaves it resolved — the service takes the resolved value.
type GatewayConnectionInput struct {
	Name          string
	URL           string
	Username      string
	Password      string
	WebhookSecret string
	Enabled       bool
}

// GatewayConnectionPatch is the partial update payload (Lite
// updateGatewayConnectionSchema). A nil field keeps the saved value;
// a non-nil empty password/webhook secret clears it.
type GatewayConnectionPatch struct {
	Name          *string
	URL           *string
	Username      *string
	Password      *string
	WebhookSecret *string
	Enabled       *bool
}

// GatewayConnectionView is the public connection shape (Lite's
// GowaConnection contract): credentials never leave the server, only
// the has_* flags.
type GatewayConnectionView struct {
	ID               string `json:"id"`
	TenantID         string `json:"tenant_id"`
	Name             string `json:"name"`
	URL              string `json:"url"`
	Username         string `json:"username"`
	HasPassword      bool   `json:"has_password"`
	HasWebhookSecret bool   `json:"has_webhook_secret"`
	Enabled          bool   `json:"enabled"`
	Status           string `json:"status"`
	LastError        string `json:"last_error"`
	LastCheckedAt    int64  `json:"last_checked_at"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

func toGatewayConnectionView(c *store.GatewayConnection) *GatewayConnectionView {
	return &GatewayConnectionView{
		ID: c.ID, TenantID: c.TenantID, Name: c.Name, URL: c.URL, Username: c.Username,
		HasPassword: c.PasswordEnc != "", HasWebhookSecret: c.WebhookSecretEnc != "",
		Enabled: c.Enabled, Status: c.Status, LastError: c.LastError,
		LastCheckedAt: c.LastCheckedAt,
		CreatedAt:     c.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     c.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// GatewayService owns the gowa_connections registry. Connections are
// tenant-owned; the platform super-admin lists every tenant's
// connections (D20) but cannot own one — mutations need a tenant.
type GatewayService struct {
	store   *store.Store
	keyPath string
}

// NewGatewayService builds the service. Secrets are encrypted with a key
// from GOWA_SETTINGS_SECRET or a <lite db path>.key file (mode 0600),
// mirroring Lite server/db/crypto.ts.
func NewGatewayService(st *store.Store) *GatewayService {
	return &GatewayService{store: st, keyPath: st.Path() + ".key"}
}

// secretsExist adapts the store's enc:v1: check for
// settingsEncryptionKey: a missing key file may only be generated
// when no encrypted secrets exist yet (L-04).
func (s *GatewayService) secretsExist(ctx context.Context) func() (bool, error) {
	return func() (bool, error) { return s.store.HasEncryptedSecrets(ctx) }
}

// tenantForWrite resolves the caller's tenant for a mutation: the
// super-admin has no tenant to own a connection (tenant_id NOT NULL,
// spec D15), so it cannot create/update/delete one.
func (s *GatewayService) tenantForWrite(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", &ValidationError{Msg: "the platform super-admin owns no gateway connections; manage connections as a tenant admin"}
	}
	return tenantID, nil
}

// ListConnections lists the caller's connections: the tenant's own, or
// every tenant's for the super-admin (D20).
func (s *GatewayService) ListConnections(ctx context.Context) ([]*GatewayConnectionView, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	var rows []*store.GatewayConnection
	if isSuper {
		rows, err = s.store.ListAllGatewayConnections(ctx)
	} else {
		rows, err = s.store.ListGatewayConnections(ctx, tenantID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]*GatewayConnectionView, 0, len(rows))
	for _, row := range rows {
		out = append(out, toGatewayConnectionView(row))
	}
	return out, nil
}

// GetConnection returns one connection the caller may see, or
// ErrNotFound across tenants (spec R-T4).
func (s *GatewayService) GetConnection(ctx context.Context, id string) (*GatewayConnectionView, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		row, err := s.store.GetGatewayConnectionByID(ctx, id)
		if err != nil {
			return nil, err
		}
		return toGatewayConnectionView(row), nil
	}
	row, err := s.store.GetGatewayConnection(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return toGatewayConnectionView(row), nil
}

// CreateConnection creates a connection. An enabled connection is
// probed first (Lite's implicit probe on save); a failed probe is 400
// CONNECTION_PROBE_FAILED and nothing is stored.
func (s *GatewayService) CreateConnection(ctx context.Context, in GatewayConnectionInput) (*GatewayConnectionView, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, &ValidationError{Msg: "connection name is required"}
	}
	if len(name) > 100 {
		return nil, &ValidationError{Msg: "connection name must not exceed 100 characters"}
	}
	cleanURL, err := ValidateGowaURL(in.URL)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.GetGatewayConnectionByName(ctx, tenantID, name); err == nil {
		return nil, gatewayError(400, "CONNECTION_NAME_TAKEN", fmt.Sprintf("connection name %q is already in use", name))
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if in.Enabled {
		client, err := NewGowaClient(GowaConfig{URL: cleanURL, Username: in.Username, Password: in.Password})
		if err != nil {
			return nil, err
		}
		if probe := client.Probe(ctx); !probe.OK {
			return nil, gatewayError(400, "CONNECTION_PROBE_FAILED", firstNonEmpty(probe.Error, "could not reach the gowa server"))
		}
	}
	passwordEnc, err := encryptSecret(in.Password, s.keyPath, s.secretsExist(ctx))
	if err != nil {
		return nil, err
	}
	webhookEnc, err := encryptSecret(in.WebhookSecret, s.keyPath, s.secretsExist(ctx))
	if err != nil {
		return nil, err
	}
	status := "connected"
	if !in.Enabled {
		status = "disabled"
	}
	row := &store.GatewayConnection{
		TenantID: tenantID, Name: name, URL: cleanURL,
		Username: strings.TrimSpace(in.Username), PasswordEnc: passwordEnc,
		WebhookSecretEnc: webhookEnc, Enabled: in.Enabled, Status: status,
	}
	created, err := s.store.CreateGatewayConnection(ctx, row)
	if err != nil {
		if errors.Is(err, store.ErrConnectionNameTaken) {
			return nil, gatewayError(400, "CONNECTION_NAME_TAKEN", fmt.Sprintf("connection name %q is already in use", name))
		}
		return nil, err
	}
	return toGatewayConnectionView(created), nil
}

// UpdateConnection applies a partial update. A credential change probes
// the effective values first (Lite: probe only when a credential field
// changes); a name/enabled-only patch never touches the network.
func (s *GatewayService) UpdateConnection(ctx context.Context, id string, patch GatewayConnectionPatch) (*GatewayConnectionView, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, err
	}
	if patch.Name == nil && patch.URL == nil && patch.Username == nil &&
		patch.Password == nil && patch.WebhookSecret == nil && patch.Enabled == nil {
		return nil, &ValidationError{Msg: "at least one field is required"}
	}
	row, err := s.store.GetGatewayConnection(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	password, err := decryptSecret(row.PasswordEnc, s.keyPath)
	if err != nil {
		return nil, err
	}
	credentialsChanged := patch.URL != nil || patch.Username != nil || patch.Password != nil
	effectiveURL, effectiveUser, effectivePass := row.URL, row.Username, password
	if patch.URL != nil {
		effectiveURL, err = ValidateGowaURL(*patch.URL)
		if err != nil {
			return nil, err
		}
	}
	if patch.Username != nil {
		effectiveUser = strings.TrimSpace(*patch.Username)
	}
	if patch.Password != nil {
		effectivePass = *patch.Password
	}
	if credentialsChanged {
		client, err := NewGowaClient(GowaConfig{URL: effectiveURL, Username: effectiveUser, Password: effectivePass})
		if err != nil {
			return nil, err
		}
		if probe := client.Probe(ctx); !probe.OK {
			return nil, gatewayError(400, "CONNECTION_PROBE_FAILED", firstNonEmpty(probe.Error, "could not reach the gowa server"))
		}
	}
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" {
			return nil, &ValidationError{Msg: "connection name is required"}
		}
		if len(name) > 100 {
			return nil, &ValidationError{Msg: "connection name must not exceed 100 characters"}
		}
		if other, err := s.store.GetGatewayConnectionByName(ctx, tenantID, name); err == nil && other.ID != id {
			return nil, gatewayError(400, "CONNECTION_NAME_TAKEN", fmt.Sprintf("connection name %q is already in use", name))
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		row.Name = name
	}
	if patch.URL != nil {
		row.URL = effectiveURL
	}
	if patch.Username != nil {
		row.Username = effectiveUser
	}
	if patch.Password != nil {
		enc, err := encryptSecret(effectivePass, s.keyPath, s.secretsExist(ctx))
		if err != nil {
			return nil, err
		}
		row.PasswordEnc = enc
	}
	if patch.WebhookSecret != nil {
		enc, err := encryptSecret(*patch.WebhookSecret, s.keyPath, s.secretsExist(ctx))
		if err != nil {
			return nil, err
		}
		row.WebhookSecretEnc = enc
	}
	if patch.Enabled != nil {
		// Enabled flips through the lifecycle setter (status 'unknown'
		// on re-enable, 'disabled' on disable) — applied below via the
		// store so the status change is atomic with the rest.
		row.Enabled = *patch.Enabled
		row.Status = "unknown"
		if !*patch.Enabled {
			row.Status = "disabled"
		}
	} else if credentialsChanged && row.Enabled {
		row.Status = "connected"
	}
	if err := s.store.UpdateGatewayConnection(ctx, row); err != nil {
		if errors.Is(err, store.ErrConnectionNameTaken) {
			return nil, gatewayError(400, "CONNECTION_NAME_TAKEN", "connection name is already in use")
		}
		return nil, err
	}
	updated, err := s.store.GetGatewayConnection(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return toGatewayConnectionView(updated), nil
}

// DeleteConnection removes a connection. NOTE (deviation from Lite):
// Lite refuses the delete while the connection still has locally-known
// devices (CONNECTION_HAS_DEVICES); this PR keeps no per-connection
// device rows yet (remote devices gain local rows in PR5's caches), so
// there is nothing to gate on — the gate lands with those rows.
// DeleteConnection deletes a gateway connection. R8 (Lite parity):
// a connection that still has known devices — cached per-connection
// device rows (PR5) — cannot be deleted; the caller must delete or
// move the devices first. The gate reads the local cache, never a live
// gateway probe. A successful delete also drops the connection's cache
// rows so a recreated connection starts clean.
func (s *GatewayService) DeleteConnection(ctx context.Context, id string) error {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return err
	}
	n, err := s.store.CountConnectionDevices(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if n > 0 {
		return gatewayError(400, "CONNECTION_HAS_DEVICES",
			fmt.Sprintf("connection still has %d known device(s) — delete or move them first", n))
	}
	if err := s.store.DeleteGatewayConnection(ctx, tenantID, id); err != nil {
		return err
	}
	_ = s.store.DeleteConnectionDevices(ctx, tenantID, id)
	return nil
}

// SetConnectionEnabled flips enabled (status follows: 'unknown' on
// re-enable, 'disabled' on disable — Lite setGowaConnectionEnabled).
func (s *GatewayService) SetConnectionEnabled(ctx context.Context, id string, enabled bool) (*GatewayConnectionView, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.SetGatewayConnectionEnabled(ctx, tenantID, id, enabled)
	if err != nil {
		return nil, err
	}
	return toGatewayConnectionView(updated), nil
}

// TestCandidate probes candidate values without writing anything
// (POST /settings/gateways/test).
func (s *GatewayService) TestCandidate(ctx context.Context, in GatewayConnectionInput) (ProbeResult, error) {
	cleanURL, err := ValidateGowaURL(in.URL)
	if err != nil {
		return ProbeResult{}, err
	}
	client, err := NewGowaClient(GowaConfig{URL: cleanURL, Username: in.Username, Password: in.Password})
	if err != nil {
		return ProbeResult{}, err
	}
	return client.Probe(ctx), nil
}

// TestConnection probes a saved connection, merging body overrides over
// the saved values (Lite: an omitted field reuses the saved value), and
// stores the probe outcome as the connection status. Probing is a read:
// the super-admin may probe any tenant's connection (R9 read visibility
// — fix round 1, I4), so this resolves through TenantFromSession, not
// tenantForWrite; the stored status is written under the connection's
// owning tenant.
func (s *GatewayService) TestConnection(ctx context.Context, id string, urlOverride, usernameOverride, passwordOverride *string) (ProbeResult, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return ProbeResult{}, err
	}
	var row *store.GatewayConnection
	if isSuper {
		row, err = s.store.GetGatewayConnectionByID(ctx, id)
		if err != nil {
			return ProbeResult{}, err
		}
	} else {
		row, err = s.store.GetGatewayConnection(ctx, tenantID, id)
		if err != nil {
			return ProbeResult{}, err
		}
	}
	password, err := decryptSecret(row.PasswordEnc, s.keyPath)
	if err != nil {
		return ProbeResult{}, err
	}
	effectiveURL, effectiveUser, effectivePass := row.URL, row.Username, password
	if urlOverride != nil && strings.TrimSpace(*urlOverride) != "" {
		effectiveURL, err = ValidateGowaURL(*urlOverride)
		if err != nil {
			return ProbeResult{}, err
		}
	}
	if usernameOverride != nil {
		effectiveUser = strings.TrimSpace(*usernameOverride)
	}
	if passwordOverride != nil && *passwordOverride != "" {
		effectivePass = *passwordOverride
	}
	client, err := NewGowaClient(GowaConfig{URL: effectiveURL, Username: effectiveUser, Password: effectivePass})
	if err != nil {
		return ProbeResult{}, err
	}
	probe := client.Probe(ctx)
	status := "connected"
	if !probe.OK {
		status = "unreachable"
		if probe.Code == "GOWA_UNAUTHORIZED" {
			status = "auth_failed"
		}
	}
	if _, err := s.store.SetGatewayConnectionStatus(ctx, row.TenantID, id, status, probe.Error); err != nil {
		return ProbeResult{}, err
	}
	return probe, nil
}

// ClientFor resolves a connection id to a live remote client: "" is the
// embedded manager (no HTTP client — the caller handles it), an unknown
// id is ErrNotFound, a disabled connection is 503 CONNECTION_DISABLED
// (Lite resolveConnectionConfig).
func (s *GatewayService) ClientFor(ctx context.Context, connectionID string) (*GowaClient, error) {
	if strings.TrimSpace(connectionID) == "" {
		return nil, gatewayError(400, "CONNECTION_NOT_REMOTE", "the embedded connection has no remote client")
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	var row *store.GatewayConnection
	if isSuper {
		row, err = s.store.GetGatewayConnectionByID(ctx, connectionID)
		if err != nil {
			return nil, err
		}
	} else {
		row, err = s.store.GetGatewayConnection(ctx, tenantID, connectionID)
		if err != nil {
			return nil, err
		}
	}
	if !row.Enabled {
		return nil, gatewayError(503, "CONNECTION_DISABLED", fmt.Sprintf("connection %q is disabled", row.Name))
	}
	password, err := decryptSecret(row.PasswordEnc, s.keyPath)
	if err != nil {
		return nil, err
	}
	return NewGowaClient(GowaConfig{URL: row.URL, Username: row.Username, Password: password})
}

// connectionWithCredentials returns a tenant-visible connection row with
// its decrypted password and webhook secret (internal use only — the
// webhook secret authenticates inbound gateway webhooks, PR6).
// WebhookSecretForConnection returns the decrypted webhook secret
// for one connection, regardless of tenant (the HMAC signature is the
// authentication for webhooks). Returns ("", nil) when the connection
// has no secret stored, and store.ErrNotFound for an unknown id.
func (s *GatewayService) WebhookSecretForConnection(ctx context.Context, connectionID string) (string, error) {
	row, err := s.store.GetGatewayConnectionByID(ctx, connectionID)
	if err != nil {
		return "", err
	}
	return decryptSecret(row.WebhookSecretEnc, s.keyPath)
}

// FirstEnabledConnection returns the first enabled connection's id and
// decrypted webhook secret (legacy route). The secret is THE first
// enabled connection's stored secret (Lite gowa-webhook.ts): when it
// stores none, the route answers 401 WEBHOOK_DISABLED — a later
// connection's secret is never substituted. ("", "", nil) when no
// enabled connection exists. Fix round 1, M4.
func (s *GatewayService) FirstEnabledConnection(ctx context.Context) (string, string, error) {
	row, err := s.store.FirstEnabledGatewayConnection(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	secret, err := decryptSecret(row.WebhookSecretEnc, s.keyPath)
	if err != nil {
		return "", "", err
	}
	return row.ID, secret, nil
}

func (s *GatewayService) connectionWithCredentials(ctx context.Context, id string) (*store.GatewayConnection, string, string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, "", "", err
	}
	var row *store.GatewayConnection
	if isSuper {
		row, err = s.store.GetGatewayConnectionByID(ctx, id)
		if err != nil {
			return nil, "", "", err
		}
	} else {
		row, err = s.store.GetGatewayConnection(ctx, tenantID, id)
		if err != nil {
			return nil, "", "", err
		}
	}
	password, err := decryptSecret(row.PasswordEnc, s.keyPath)
	if err != nil {
		return nil, "", "", err
	}
	webhookSecret, err := decryptSecret(row.WebhookSecretEnc, s.keyPath)
	if err != nil {
		return nil, "", "", err
	}
	return row, password, webhookSecret, nil
}
