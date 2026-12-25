package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// Tenant-scope guard (expert-review F-15). Tenant isolation used to
// rest on convention alone: nothing stopped a new store method on a
// tenant-owned table from forgetting its tenant_id filter, and the
// first symptom would be a cross-tenant leak. This test makes the
// convention structural for the store boundary:
//
//   - every exported *Store method must take an explicit tenantID
//     parameter (string today, TenantID as boundaries migrate), OR
//   - be listed below with the reason it legitimately has no tenant
//     scope: platform rows (plans/tenants/trial/system roles),
//     identity rows resolved from a credential or user id (the tenant
//     is derived from the row itself), background sweeps that iterate
//     all tenants and read tenant_id off each row, or a struct
//     parameter that carries TenantID.
//
// A new method with no tenant scope and no allowlist entry fails CI.
// The allowlist is rot-checked both ways: an entry for a method that
// gained a tenantID parameter, or that no longer exists, also fails,
// so the list can only shrink as F-15 migration proceeds. Adding an
// entry requires naming which of the four reasons above applies —
// "the caller already checked" is not one of them.
var tenantScopeAllowlist = map[string]string{
	// Platform scope: rows owned by the platform, not a tenant
	// (super-admin surface, R20-gated above the store).
	"CreatePlan": "platform", "GetPlan": "platform", "ListPlans": "platform",
	"ListLandingPlans": "platform", "UpdatePlan": "platform", "DeletePlan": "platform",
	"CreateTenant": "platform", "CreateTenantWithAdmin": "platform",
	"GetTenant": "platform", "ListTenants": "platform",
	"UpdateTenant": "platform", "DeleteTenant": "platform",
	"CreateSuperAdmin": "platform", "CountSuperAdmins": "platform",
	"IsSuperAdminUser": "platform", // platform identity, no tenant
	"GetTrialSettings": "platform", "UpdateTrialSettings": "platform",
	"CreateTrialPlanSnapshot": "platform", "CreateTrialSignup": "platform",
	"ListSystemRoles": "platform", "RoleSlugExists": "platform",
	"GenerateCustomRoleSlug": "platform",
	"Path":                   "platform", "Close": "platform",
	"HasEncryptedSecrets": "platform", "SchemaVersion": "platform",
	"ExecForTest": "platform", // cross-package test helper, F-21 rationale

	// Identity scope: resolved from a credential, token or user id;
	// the tenant is read off the resolved row, never supplied by the
	// caller, so there is no tenant argument to forget.
	"AuthenticateUser": "identity", "CreateSession": "identity",
	"GetSessionUser": "identity", "SessionUserForUser": "identity",
	"DeleteSession": "identity", "DeleteAllSessionsForUser": "identity",
	"HasActiveSession": "identity", "GetUserPreferences": "identity",
	"SetUserPreferences": "identity", "GetRoleBySlug": "identity",
	"GetRoleByID": "identity", "GetRolePermissions": "identity",
	"ChangeOwnPassword": "identity", "GetUserDeviceAccess": "identity",
	"SetUserActive": "identity", "GetUserByID": "identity",
	"GetUserByUsername": "identity",

	// Background scope: cross-tenant job sweeps; each returned row
	// carries its tenant_id and the caller acts per row.
	"ListPendingAwayReplies": "background", "GetPendingAwayReply": "background",
	"DeleteClaimedPendingAwayReplies": "background", // boot cleanup of already-fired rows
	"ListEnabledDailyResets":          "background", "ListAllTenantMedia": "background",
	"ListTenantDiskQuotas": "background", "MaxCachedSeq": "background",
	"ListAllGatewayConnections": "background", "ListAllConnectionDevices": "background",
	"GetGatewayConnectionByID":      "background", // webhook/super-admin resolve by global id; row carries tenant_id
	"FirstEnabledGatewayConnection": "background", // legacy webhook route; row carries tenant_id
	"FindCachedDevicesByGateway":    "background", "ListAllScheduleOwnership": "background",
	"PurgeExpiredDedupState": "background", "ListAllDeviceMappings": "background",
	"GetConnectionTenant":           "background", // resolves tenant FROM the row
	"GetDeviceTenant":               "background", // resolves tenant FROM the row
	"GetDeviceTenantExpiry":         "background", // resolves tenant+expiry FROM the row
	"ConnectionOwnsDevice":          "background", // compares tenant FROM both rows
	"UnmapDevice":                   "background", // device id is globally unique
	"ListExpiryDisconnectedDevices": "background", // renewal sweep, rows carry tenant_id
	"ListDueBlastCampaigns":         "background", // blast engine sweep, rows carry tenant_id
	"ReclaimStaleBlastSending":      "background", // blast lease reclaim across tenants
	"ProcessBlastOptOutPending":     "background", // STOP outbox sweep, rows carry tenant_id

	// Struct scope: the tenant travels inside the parameter struct
	// (GatewayConnection.TenantID, User.TenantID, ConnectionDevice.TenantID,
	// IngestDrop.TenantID).
	"CreateGatewayConnection": "struct", "UpdateGatewayConnection": "struct",
	"UpsertConnectionDevice": "struct", "RecordIngestDrops": "struct",
	"CreateUser": "struct", "CreateUserWithDeviceAccess": "struct",
	"ClaimAndPersistGatewayMessages": "struct", // each batch item carries TenantID
	// Blast: BlastCampaign/BlastRecipient/BlastOptOut/BlastAuditEntry
	// all carry TenantID inside the parameter struct.
	"CreateBlastCampaign": "struct", "CompleteBlastCampaignIfDone": "struct",
	"FinishBlastRecipient": "struct", "AddBlastOptOut": "struct",
	"DecideBlastSend": "struct", "RecheckBlastSend": "struct",
	"UnclaimBlastRecipient": "struct",
	"InsertBlastAudit":      "struct",
}

// tenantGuardViolations reports every breach of the guard for a set
// of exported store methods (name -> has explicit tenantID parameter)
// against an allowlist. Split out so the failure modes are unit
// tested on synthetic input, not only against today's tree.
func tenantGuardViolations(methods map[string]bool, allow map[string]string) []string {
	var out []string
	for name, hasTenant := range methods {
		_, allowed := allow[name]
		switch {
		case !hasTenant && !allowed:
			out = append(out, name+": exported store method without tenantID parameter and no allowlist reason (F-15)")
		case hasTenant && allowed:
			out = append(out, name+": allowlist entry is stale, method now takes tenantID — remove the entry")
		}
	}
	for name := range allow {
		if _, ok := methods[name]; !ok {
			out = append(out, name+": allowlist entry for a method that no longer exists — remove the entry")
		}
	}
	sort.Strings(out)
	return out
}

func TestStoreMethodsCarryTenantScope(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || !fn.Name.IsExported() {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); !ok || id.Name != "Store" {
				continue
			}
			hasTenant := false
			for _, field := range fn.Type.Params.List {
				for _, param := range field.Names {
					if param.Name == "tenantID" {
						hasTenant = true
					}
				}
			}
			methods[fn.Name.Name] = hasTenant
		}
	}
	if len(methods) == 0 {
		t.Fatal("no exported store methods found — guard is scanning the wrong directory")
	}
	for _, v := range tenantGuardViolations(methods, tenantScopeAllowlist) {
		t.Error(v)
	}
}

// The guard must actually bite: a hypothetical new tenant-table
// method without tenant scope fails, and stale allowlist entries
// fail in both rot directions.
func TestTenantGuardViolationsBite(t *testing.T) {
	methods := map[string]bool{
		"ListWidgets": true,  // scoped: fine
		"GetWidget":   false, // unscoped, unlisted: violation
		"ListPlans":   false, // unscoped, allowlisted: fine
		"GetGadget":   true,  // scoped but allowlisted: rot
	}
	allow := map[string]string{
		"ListPlans": "platform",
		"GetGadget": "platform",
		"Gone":      "platform", // no such method: rot
	}
	got := tenantGuardViolations(methods, allow)
	if len(got) != 3 {
		t.Fatalf("want 3 violations, got %v", got)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"GetWidget", "GetGadget", "Gone"} {
		if !strings.Contains(joined, want) {
			t.Errorf("violations missing %s: %v", want, got)
		}
	}
	if v := tenantGuardViolations(map[string]bool{"ListWidgets": true}, nil); len(v) != 0 {
		t.Errorf("clean set must pass, got %v", v)
	}
}
