// Package ui serves the vendored Gowa-Lite frontend (built dist/) at /,
// with an SPA fallback for client-side routes.
//
// The frontend is a deliberate vendored build artifact (spec D5): the
// built output of Lite@ef62f3c lives under dist/ and is embedded with
// go:embed. Rebuild it with scripts/rebuild-lite-ui.sh — never edit the
// vendored files by hand.
//
// The handler NEVER captures paths owned by other mounts — /api/*,
// /health, /gowa/*, /statics/*, /mcp/* — it calls Next() for those so the
// owning route answers (or Fiber answers 404 when none matches).
//
// Route-order note: the handler is mounted on apiGroup BEFORE the
// device-scoped group (which must stay last — see
// TestDeviceGroupIsRegisteredLast), so it also passes through every
// first segment owned by GOWA's own REST API (/app, /call, /chat,
// /group, /labels, /message, /newsletter, /send, /user, /ws,
// /chatwoot, /devices). Otherwise a GET to e.g. /app/login would be
// answered with the SPA instead of the API (spec D11: GOWA REST
// stays). Lite has no SPA route under any of those segments, so
// reserving them costs the UI nothing. If a future GOWA route adds a
// new first segment, add it here.
//
// The one genuine collision is exact GET /chats: GOWA's ListChats API
// and Lite's /chats page (its default landing route after login) share
// the path. It is disambiguated by Accept: a browser navigation
// (Accept contains text/html) gets the SPA; an API client
// (Accept: application/json, */*, or absent) falls through to the API.
// Lite's frontend never calls GOWA's /chats — it calls /api/* — and
// gowa-ui calls it with an API Accept, so both sides keep working.
package ui

import (
	"embed"
	"io/fs"
	"log"
	"mime"
	"path"
	"strings"

	"github.com/gofiber/fiber/v3"
)

//go:embed dist/*
var distFS embed.FS

// distRoot is distFS rooted at dist/, so lookups use bare relative paths.
var distRoot, _ = fs.Sub(distFS, "dist")

// reservedPrefixes are the path prefixes owned by other mounts. The Lite
// handler must never answer for these — it calls Next() instead.
//
// First line: the brief's list (other mounts). Second line: GOWA's own
// REST API first segments (see the package doc — route-order note).
var reservedPrefixes = []string{
	"/api", "/health", "/gowa", "/statics", "/mcp",
	"/app", "/call", "/chat", "/group", "/labels", "/message", "/newsletter",
	"/send",
	"/user", "/ws", "/chatwoot", "/devices",
}

// contentTypes covers extensions Go's mime package does not reliably know
// on every system (notably .woff2 and .js charset handling).
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json",
	".map":   "application/json",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".svg":   "image/svg+xml",
	".ico":   "image/x-icon",
	".webp":  "image/webp",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".txt":   "text/plain; charset=utf-8",
}

// Handler returns a Fiber handler serving the vendored Lite UI.
//
// prefix is the mount prefix the app serves the UI under —
// config.AppBasePath, or "" when unset. The handler strips it before
// looking a path up in dist/ and before checking the reserved prefixes.
func Handler(prefix string) fiber.Handler {
	prefix = strings.TrimSuffix(strings.TrimSpace(prefix), "/")
	if prefix != "" {
		// L-21 / F-17: Lite does not support AppBasePath — the UI
		// calls /api and /ws at the root, so under a base path the
		// panel silently breaks while the device surface works.
		// Base-path support itself is an owner decision (D30 seam
		// in rest.go); until then this must be loud at startup,
		// never a silent half-working deployment.
		log.Printf("lite: WARNING AppBasePath %q is set — Wasla (Lite UI/API/WS) does not support a base path (L-21); keep AppBasePath empty in any deployment that includes Wasla, or the panel will not work", prefix)
	}
	return func(c fiber.Ctx) error {
		if c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead {
			return c.Next()
		}
		reqPath := c.Path()
		if prefix != "" {
			if reqPath != prefix && !strings.HasPrefix(reqPath, prefix+"/") {
				return c.Next()
			}
			reqPath = strings.TrimPrefix(reqPath, prefix)
			if reqPath == "" {
				reqPath = "/"
			}
		}
		if isReserved(reqPath) {
			return c.Next()
		}
		// F-17: Lite init failed — say so (503) instead of serving
		// an app shell whose every /api call 404s.
		if LiteUnavailableReason() != "" {
			return serveDegraded(c)
		}
		// Exact /chats is shared with GOWA's ListChats API (see package
		// doc): browser navigation gets the SPA, API clients fall through.
		if reqPath == "/chats" || reqPath == "/chats/" {
			if strings.Contains(c.Get(fiber.HeaderAccept), "text/html") {
				return serveIndex(c)
			}
			return c.Next()
		}
		rel := strings.TrimPrefix(reqPath, "/")
		if rel == "" {
			return serveIndex(c)
		}
		cleaned := path.Clean("/" + rel)
		cleaned = strings.TrimPrefix(cleaned, "/")
		if cleaned == "" || cleaned == "." || cleaned == ".." ||
			strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
			return c.Next()
		}
		if info, err := fs.Stat(distRoot, cleaned); err == nil && !info.IsDir() {
			return serveFile(c, cleaned)
		}
		// Unknown path: SPA fallback — the React router takes over.
		return serveIndex(c)
	}
}

// isReserved reports whether rel is exactly a reserved prefix or below one.
func isReserved(rel string) bool {
	for _, p := range reservedPrefixes {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// serveIndex serves dist/index.html with no-cache semantics: it is the
// entry point and must never be stale after a re-vendor.
func serveIndex(c fiber.Ctx) error {
	body, err := fs.ReadFile(distRoot, "index.html")
	if err != nil {
		return c.Next()
	}
	c.Set(fiber.HeaderCacheControl, "no-cache")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	c.Type("html")
	return c.Send(body)
}

// serveFile serves one vendored asset. Files under /assets/ carry hashed
// filenames, so they are immutable; anything else is no-cache.
func serveFile(c fiber.Ctx, name string) error {
	body, err := fs.ReadFile(distRoot, name)
	if err != nil {
		return c.Next()
	}
	if strings.HasPrefix(name, "assets/") {
		c.Set(fiber.HeaderCacheControl, "public, max-age=31536000, immutable")
	} else {
		c.Set(fiber.HeaderCacheControl, "no-cache")
	}
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	c.Set(fiber.HeaderContentType, contentTypeFor(name))
	return c.Send(body)
}

// contentTypeFor resolves the content type for a vendored file name.
func contentTypeFor(name string) string {
	if ct, ok := contentTypes[strings.ToLower(path.Ext(name))]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}
