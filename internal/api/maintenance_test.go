package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func maintenanceFixture(t *testing.T, env *testEnv) model.Item {
	t.Helper()
	env.scan(t)
	page, _ := env.srv.currentIndex().Items(index.Query{Limit: 10})
	items := page.Items
	if len(items) != 1 {
		t.Fatalf("expected one fixture item, got %d", len(items))
	}
	return items[0]
}

func maintenanceRequestCheck(t *testing.T, method, url, token, body string, status, code int) envelopeBody {
	t.Helper()
	res, value := doRequest(t, method, url, token, body)
	defer res.Body.Close()
	if res.StatusCode != status || value.Code != code {
		t.Fatalf("%s %s: HTTP %d code %d data %s, want HTTP %d code %d", method, url, res.StatusCode, value.Code, value.Data, status, code)
	}
	return value
}

func maintenanceInputJSON(t *testing.T, requests ...maintenanceInput) string {
	t.Helper()
	body, err := json.Marshal(maintenanceRequest{Library: "lib", Steps: requests})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestMaintenancePlanPreviewApplyAudit(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	ctx := context.Background()
	if err := env.srv.users.PutUserData(ctx, model.UserData{UserID: userstore.DefaultUserID, ItemID: item.ID, PlaybackPositionTicks: 420000, IsFavorite: true}); err != nil {
		t.Fatal(err)
	}
	base := env.server.URL + "/api/v1"
	const admin = "admin-token"
	body := maintenanceInputJSON(t, maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "RENAMED"})
	maintenanceRequestCheck(t, "POST", base+"/plans", "read-token", body, 403, CodeForbidden)
	maintenanceRequestCheck(t, "POST", base+"/plans?api_key="+admin, "", body, 401, CodeUnauthorized)
	maintenanceRequestCheck(t, "GET", base+"/plans/missing", admin, "", 404, CodePlanNotFound)
	maintenanceRequestCheck(t, "POST", base+"/plans", admin, "{} {}", 400, CodeInvalidBody)
	maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t, maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "../escape"}), 400, CodePlanPath)

	create := maintenanceRequestCheck(t, "POST", base+"/plans", admin, body, 200, CodeOK)
	plan := decodeJSON[maintenancePlan](t, create.Data)
	dest := filepath.Join(env.root, "RENAMED")
	if plan.Status != "ready" || len(plan.Steps) != 1 || plan.Steps[0].To != dest || plan.Summary.Bytes <= 5 || len(plan.Conflicts) != 0 {
		t.Fatalf("preview: %s", create.Data)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("preview changed disk: %v", err)
	}
	preview := maintenanceRequestCheck(t, "GET", base+"/plans/"+plan.ID, admin, "", 200, CodeOK)
	if strings.TrimSpace(string(create.Data)) != strings.TrimSpace(string(preview.Data)) {
		t.Fatalf("preview differs after persistence: %s != %s", create.Data, preview.Data)
	}

	apply := maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 200, CodeOK)
	done := decodeJSON[maintenancePlan](t, apply.Data)
	if done.Status != "applied" || done.Steps[0].State != "done" || done.AppliedAt == 0 {
		t.Fatalf("apply: %s", apply.Data)
	}
	for _, name := range []string{"API-001.mkv", "API-001.nfo", "poster.png", "fanart.png"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(item.Folder); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("original still present: %v", err)
	}
	page, _ := env.srv.currentIndex().Items(index.Query{Limit: 10})
	env.srv.scanWG.Wait()
	page, _ = env.srv.currentIndex().Items(index.Query{Limit: 10})
	items := page.Items
	if len(items) != 1 || items[0].ID != item.ID || !strings.HasPrefix(items[0].Path, dest+"/") || !strings.HasPrefix(items[0].NFOPath, dest+"/") {
		t.Fatalf("index paths: %+v", items)
	}
	snapshot, err := env.store.LoadSnapshot(ctx)
	if err != nil || len(snapshot.Items) != 1 || snapshot.Items[0].ID != item.ID || snapshot.Items[0].Path != filepath.Join(dest, "API-001.mkv") {
		t.Fatalf("calibrated catalog: %+v, %v", snapshot.Items, err)
	}
	user, err := env.srv.users.UserData(ctx, userstore.DefaultUserID, item.ID)
	if err != nil || user.PlaybackPositionTicks != 420000 || !user.IsFavorite {
		t.Fatalf("user state after calibration: %+v, %v", user, err)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 200, CodePlanCompleted)
	audit := maintenanceRequestCheck(t, "GET", base+"/operations?plan_id="+plan.ID, admin, "", 200, CodeOK)
	entries := decodeJSON[struct{ Items []maintenanceOperation }](t, audit.Data).Items
	if len(entries) != 1 || entries[0].Result != "ok" || entries[0].Actor != "config:admin" || entries[0].To != dest {
		t.Fatalf("audit: %s", audit.Data)
	}
}

func TestMaintenanceConflictsAndCleanup(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	base := env.server.URL + "/api/v1"
	for name, data := range map[string]string{"API-001.srt": "subtitle", "API-001.nfo.bak": "old", "API-001.tmp": "temp", "unrelated.json": "user data"} {
		if err := os.WriteFile(filepath.Join(item.Folder, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(env.root, "collision"), 0o755); err != nil {
		t.Fatal(err)
	}
	const admin = "admin-token"
	input := maintenanceInputJSON(t,
		maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "collision"},
		maintenanceInput{Kind: "cleanup", ItemID: item.ID, Targets: []string{"subtitle", "stale_nfo", "temporary"}},
		maintenanceInput{Kind: "mkdir", Path: "NEW"},
	)
	preview := maintenanceRequestCheck(t, "POST", base+"/plans", admin, input, 200, CodeOK)
	plan := decodeJSON[maintenancePlan](t, preview.Data)
	if len(plan.Conflicts) != 1 || plan.Conflicts[0].Code != CodePlanCollision || len(plan.Steps) != 5 {
		t.Fatalf("preview: %s", preview.Data)
	}
	// The change after preview must fail independently of the other operations.
	if err := os.WriteFile(filepath.Join(item.Folder, "API-001.srt"), []byte("changed subtitle"), 0o600); err != nil {
		t.Fatal(err)
	}
	applied := maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 207, CodePlanPartial)
	done := decodeJSON[maintenancePlan](t, applied.Data)
	if done.Steps[0].State != "skipped" || done.Steps[2].Code != CodePlanChanged || done.Steps[4].State != "done" {
		t.Fatalf("unexpected step outcomes: %s", applied.Data)
	}
	for _, name := range []string{"API-001.nfo.bak", "API-001.tmp"} {
		if _, err := os.Lstat(filepath.Join(item.Folder, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("cleanup retained %s: %v", name, err)
		}
	}
	for _, name := range []string{"API-001.mkv", "API-001.nfo", "API-001.srt", "unrelated.json"} {
		if _, err := os.Stat(filepath.Join(item.Folder, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMaintenanceRecoveryRecognizesCommittedRename(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	ctx := context.Background()
	plan, code := env.srv.previewMaintenance(ctx, maintenanceRequest{Library: "lib", Steps: []maintenanceInput{
		{Kind: "rename", ItemID: item.ID, NewName: "RECOVERED"},
	}})
	if code != CodeOK || len(plan.Conflicts) != 0 {
		t.Fatalf("preview failed: %d %+v", code, plan)
	}
	plan.actor = "config:admin"
	if err := env.srv.saveMaintenancePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().ExecContext(ctx, `UPDATE plans SET status='applied' WHERE id=?`, plan.ID); err != nil {
		t.Fatal(err)
	}
	st := plan.Steps[0]
	if err := os.Rename(st.From, st.To); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.RecoverMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := env.srv.loadMaintenancePlan(ctx, plan.ID)
	if err != nil || done.AppliedAt == 0 || done.Steps[0].State != "done" {
		t.Fatalf("recovered %+v: %v", done, err)
	}
	if err := env.srv.RecoverMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	audit, err := env.srv.maintenanceOperations(ctx, plan.ID, 10)
	if err != nil || len(audit) != 1 {
		t.Fatalf("audit %+v: %v", audit, err)
	}
}

func TestMaintenanceCrossLibraryAndSymlinkBoundary(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	target := t.TempDir()
	outside := t.TempDir()
	_, code, _ := env.srv.updateLibrarySettings(config.Library{ID: "target", Name: "Target", Roots: []string{target}})
	if code != CodeOK {
		t.Fatalf("register target: %d", code)
	}
	link := filepath.Join(target, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	base := env.server.URL + "/api/v1"
	const admin = "admin-token"
	move := maintenanceInput{Kind: "move", ItemID: item.ID, TargetLibrary: "target", TargetPath: "escape"}
	preview := maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t, move), 200, CodeOK)
	plan := decodeJSON[maintenancePlan](t, preview.Data)
	if len(plan.Conflicts) != 1 || plan.Conflicts[0].Code != CodePlanPath {
		t.Fatalf("symlink preview: %s", preview.Data)
	}
	move.TargetPath = ""
	move.TargetRoot = outside
	rejected := maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t, move), 200, CodeOK)
	if conflicts := decodeJSON[maintenancePlan](t, rejected.Data).Conflicts; len(conflicts) != 1 || conflicts[0].Code != CodePlanPath {
		t.Fatalf("unconfigured destination root: %s", rejected.Data)
	}
	move.TargetRoot = target
	preview = maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t, move), 200, CodeOK)
	plan = decodeJSON[maintenancePlan](t, preview.Data)
	if len(plan.Conflicts) != 0 {
		t.Fatalf("move preview: %s", preview.Data)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 200, CodeOK)
	if _, err := os.Stat(filepath.Join(target, filepath.Base(item.Folder), filepath.Base(item.Path))); err != nil {
		t.Fatal(err)
	}
	if found, _ := os.ReadDir(outside); len(found) != 0 {
		t.Fatalf("symlink target touched: %v", found)
	}
}

func TestMaintenanceMovesVersionsAsOneItem(t *testing.T) {
	env := newTestEnv(t)
	folder := filepath.Join(env.root, "API-001")
	for name, contents := range map[string]string{"API-001 - 2160p.mp4": "alternate bytes", "API-001 - 2160p.en.srt": "alternate subtitle"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	item := maintenanceFixture(t, env)
	if len(item.Sources) != 2 {
		t.Fatalf("fixture did not group versions: %+v", item.Sources)
	}
	const admin = "admin-token"
	base := env.server.URL + "/api/v1"
	refused := maintenanceRequestCheck(t, "POST", base+"/plans", admin,
		maintenanceInputJSON(t, maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "DIFFERENT"}), 200, CodeOK)
	conflict := decodeJSON[maintenancePlan](t, refused.Data)
	if len(conflict.Conflicts) != 1 || conflict.Conflicts[0].Code != CodePlanState {
		t.Fatalf("unsafe rename preview: %s", refused.Data)
	}
	skipped := maintenanceRequestCheck(t, "POST", base+"/plans/"+conflict.ID+"/apply", admin, "", 200, CodeOK)
	if decodeJSON[maintenancePlan](t, skipped.Data).Steps[0].State != "skipped" {
		t.Fatalf("unsafe rename apply: %s", skipped.Data)
	}
	target := t.TempDir()
	if _, code, _ := env.srv.updateLibrarySettings(config.Library{ID: "versions", Name: "Versions", Roots: []string{target}}); code != CodeOK {
		t.Fatalf("add target library: %d", code)
	}
	move := maintenanceRequestCheck(t, "POST", base+"/plans", admin,
		maintenanceInputJSON(t, maintenanceInput{Kind: "move", ItemID: item.ID, TargetLibrary: "versions"}), 200, CodeOK)
	p := decodeJSON[maintenancePlan](t, move.Data)
	to := filepath.Join(target, "API-001")
	if len(p.Conflicts) != 0 || len(p.Steps) != 1 || p.Steps[0].To != to {
		t.Fatalf("group move preview: %s", move.Data)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+p.ID+"/apply", admin, "", 200, CodeOK)
	env.srv.scanWG.Wait()
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 || snapshot.Items[0].ID != item.ID ||
		snapshot.Items[0].LibraryID != "versions" || len(snapshot.Items[0].Sources) != 2 {
		t.Fatalf("group after calibration: %+v, %v", snapshot.Items, err)
	}
	for _, name := range []string{"API-001.mkv", "API-001 - 2160p.mp4", "API-001 - 2160p.en.srt", "API-001.nfo", "poster.png"} {
		if _, err := os.Stat(filepath.Join(to, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMaintenanceApplyReplaysWhenAuditCommitFails(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	const admin = "admin-token"
	base := env.server.URL + "/api/v1"
	ctx := context.Background()
	created := maintenanceRequestCheck(t, "POST", base+"/plans", admin,
		maintenanceInputJSON(t, maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "REPLAY"}), 200, CodeOK)
	plan := decodeJSON[maintenancePlan](t, created.Data)
	if _, err := env.store.DB().ExecContext(ctx, `CREATE TRIGGER reject_audit BEFORE INSERT ON operations
		BEGIN SELECT RAISE(FAIL,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 500, CodeInternal)
	pending := maintenanceRequestCheck(t, "GET", base+"/plans/"+plan.ID, admin, "", 200, CodeOK)
	inProgress := decodeJSON[maintenancePlan](t, pending.Data)
	if inProgress.Status != "applied" || inProgress.AppliedAt != 0 || inProgress.Steps[0].State != "pending" {
		t.Fatalf("pending state was lost: %s", pending.Data)
	}
	if _, err := os.Stat(filepath.Join(env.root, "REPLAY", "API-001.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().ExecContext(ctx, `DROP TRIGGER reject_audit`); err != nil {
		t.Fatal(err)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 200, CodeOK)
	audit, err := env.srv.maintenanceOperations(ctx, plan.ID, 1)
	if err != nil || len(audit) != 1 || audit[0].Result != "ok" {
		t.Fatalf("replayed audit: %+v, %v", audit, err)
	}
}

func TestMaintenanceProtectionAndExecutionLease(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	ctx := context.Background()
	lib := env.srv.cfg.Libraries[0]
	policy := []string{"subtitle"}
	lib.ProtectedPatterns = []string{"Protected"}
	lib.CleanupPolicy = &policy
	env.srv.cfg.Libraries = []config.Library{lib}
	const admin = "admin-token"
	base := env.server.URL + "/api/v1"
	maintenanceRequestCheck(t, "POST", base+"/plans", admin,
		maintenanceInputJSON(t, maintenanceInput{Kind: "cleanup", ItemID: item.ID, Targets: []string{"principal"}}), 403, CodePlanDeleteDenied)
	maintenanceRequestCheck(t, "GET", base+"/operations?limit=0", admin, "", 400, CodeOutOfRange)
	protected := maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t,
		maintenanceInput{Kind: "mkdir", Path: "protected"},
		maintenanceInput{Kind: "cleanup", ItemID: item.ID, Targets: []string{"sample"}},
	), 200, CodeOK)
	conflicts := decodeJSON[maintenancePlan](t, protected.Data).Conflicts
	if len(conflicts) != 2 || conflicts[0].Code != CodePlanProtected || conflicts[1].Code != CodePlanDeleteDenied {
		t.Fatalf("protection preview: %s", protected.Data)
	}
	unprotected := maintenanceRequestCheck(t, "POST", base+"/plans", admin, maintenanceInputJSON(t,
		maintenanceInput{Kind: "rename", ItemID: item.ID, NewName: "safe"}), 200, CodeOK)
	plan := decodeJSON[maintenancePlan](t, unprotected.Data)
	env.srv.tasks.mu.Lock()
	env.srv.tasks.running[""] = "scan fixture"
	env.srv.tasks.mu.Unlock()
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 409, CodePlanBusy)
	env.srv.tasks.mu.Lock()
	delete(env.srv.tasks.running, "")
	env.srv.tasks.mu.Unlock()
	if err := env.srv.users.StartSession(ctx, userstore.Session{PlaySessionID: "playing", UserID: userstore.DefaultUserID, ItemID: item.ID}, nil); err != nil {
		t.Fatal(err)
	}
	busy := maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 409, CodePlanBusy)
	outcome := decodeJSON[maintenancePlan](t, busy.Data)
	if outcome.Status != "failed" || outcome.Steps[0].State != "failed" || outcome.Steps[0].Code != CodePlanBusy {
		t.Fatalf("busy step: %s", busy.Data)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatal(err)
	}
	maintenanceRequestCheck(t, "POST", base+"/plans/"+plan.ID+"/apply", admin, "", 200, CodePlanCompleted)
}

func TestMaintenanceStagedCopyCanResume(t *testing.T) {
	env := newTestEnv(t)
	item := maintenanceFixture(t, env)
	ctx := context.Background()
	p, code := env.srv.previewMaintenance(ctx, maintenanceRequest{Library: "lib", Steps: []maintenanceInput{{Kind: "rename", ItemID: item.ID, NewName: "COPIED"}}})
	if code != CodeOK || len(p.Conflicts) != 0 {
		t.Fatalf("prepare copy: %+v, %d", p, code)
	}
	if err := env.srv.saveMaintenancePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	st := &p.Steps[0]
	root, err := maintenanceOpenRoot(env.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	from, to := filepath.Base(st.From), filepath.Base(st.To)
	stage := maintenanceTemp(to, st.ID, "target")
	if err := root.MkdirAll(filepath.Join(stage, "entry"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(filepath.Join(stage, "entry", "partial"), []byte("interrupted copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorded, err := maintenanceAt(root, stage)
	if err != nil {
		t.Fatal(err)
	}
	st.meta.Staging = &recorded
	if err := env.srv.saveMaintenanceStepMeta(ctx, st); err != nil {
		t.Fatal(err)
	}
	p, err = env.srv.loadMaintenancePlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	st = &p.Steps[0]
	if err := env.srv.maintenancePublish(ctx, root, from, root, to, st); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{from, to} {
		data, err := root.ReadFile(filepath.Join(rel, "API-001.mkv"))
		if err != nil || string(data) != "video" {
			t.Fatalf("%s: contents %q, %v", rel, data, err)
		}
	}
	if _, err := root.Lstat(filepath.Join(to, "partial")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("incomplete copy leaked: %v", err)
	}
	if err := env.srv.maintenancePublish(ctx, root, from, root, to, st); err != nil {
		t.Fatalf("replay committed copy: %v", err)
	}
	if err := root.WriteFile(filepath.Join(to, "API-001.mkv"), []byte("tampered destination"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.maintenancePublish(ctx, root, from, root, to, st); maintenanceCode(err) != CodePlanChanged {
		t.Fatalf("tampered publication: %v", err)
	}
	data, err := root.ReadFile(filepath.Join(from, "API-001.mkv"))
	if err != nil || string(data) != "video" {
		t.Fatalf("source after tampering: %q, %v", data, err)
	}
}
