package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/httpapi"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillsource"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillsource/skillsourcetest"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"github.com/verdantflarehub/verdantflare-service-control/internal/storetest"
)

// TestSkillVersionOfficialInputsPostgres runs only in the isolated Center Job.
// GitHub archives are fetched before deploying the no-egress Pod. The fixture
// transport serves the immutable bytes over loopback. Source attestation on
// GitHub and real Hub/Login browser acceptance have separate evidence.
func TestSkillVersionOfficialInputsPostgres(t *testing.T) {
	dir := os.Getenv("CONTROL_SKILL_VERSION_OFFICIAL_INPUTS")
	if dir == "" {
		t.Skip("official archives in a disposable Center workload required")
	}
	if os.Getenv("CONTROL_SKILL_VERSION_TEST_DATABASE_URL") == "" {
		t.Fatal("no disposable database configured for official archives")
	}

	const (
		operator     = "00000000-0000-4000-8000-000000000001"
		member       = "00000000-0000-4000-8000-000000000002"
		operatorOrg  = "org_verdantflare"
		memberOrg    = "org_skill_version_members"
		version      = "1.0.0-acceptance.20261205.2"
		formalCommit = "9af1c96497cbffacd7a63d8d8ce52da210a2f9e5"
		artifact     = "verdantflare-artifact"
		project      = "verdantflare-project"
		specialist   = "verdantflare-meta-update"
		legacy       = "0.1.1-public.20261203.1"
	)
	type sourceInput struct {
		id, digest, commit string
	}
	legacySource := sourceInput{legacy, "90a29bdc5634de2ba95297ffa1ea962fc4b39fcf7383ff4025cbbd7f88f52e0a", "7ed06e3c887cbead8fc5963fc2af893b7529650e"}
	artifactSource := sourceInput{"77bad9f024cdb2dfc0dbcf5927a63fafd10fd1ec9678ce8b9972fb1489d002de", "d194896fd2a9b40aaf0d5210c38e63e56ad9733ecbf4338a4637f8ae37f803c3", formalCommit}
	specialistSource := sourceInput{"16f636c2d0a5712fb2c83a5345bbfba172673b0b01c1e87596e3a96cee723a48", "5bc81a5adcc56b22967dbe178b25fd24678adf687bd2d41671a3322638a66b4f", formalCommit}
	origin := skillsourcetest.New(t, "")
	legacyFiles := map[string]skillrelease.File{}
	for _, input := range []sourceInput{legacySource, artifactSource, specialistSource} {
		data, err := os.ReadFile(filepath.Join(dir, skillsource.TagPrefix+input.id+".zip"))
		if err != nil || skillsourcetest.SHA256(data) != input.digest {
			t.Fatalf("official input %s missing or differs from its GitHub asset", input.id)
		}
		origin.Put(input.id, skillsourcetest.Release{Archive: data, Commit: input.commit})
		if input == legacySource {
			bundle, err := skillrelease.ParseHandoffInput(data)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range bundle.Files {
				legacyFiles[file.Name] = file
			}
		}
	}
	source, err := skillsource.New(origin.API.URL, skillsourcetest.Repository, "")
	if err != nil {
		t.Fatal(err)
	}

	browserFixture := os.Getenv("CONTROL_SKILL_VERSION_BROWSER_FIXTURE") == "true"
	browserMember := os.Getenv("CONTROL_SKILL_VERSION_BROWSER_MEMBER") == "true"
	if browserMember && !browserFixture {
		t.Fatal("temporary Login member requires the isolated browser fixture")
	}
	deadline := 90 * time.Second
	if browserFixture {
		deadline = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	_, runtimeDSN := storetest.PrepareSkillVersions(t, ctx)
	repo, err := store.OpenPostgres(runtimeDSN, 7, 3, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if _, _, err := repo.GrantSkillOperator(ctx, operator, operatorOrg); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateManagedOrganization(ctx, domain.Organization{OrganizationID: memberOrg, Name: "Isolated test organization"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.BindLoginUser(ctx, memberOrg, member, "member@skill-version.example.invalid", "成员"); err != nil {
		t.Fatal(err)
	}
	for _, file := range legacyFiles {
		if file.Kind != "package" {
			continue
		}
		entry, err := repo.SkillEntry(ctx, file.SkillID)
		if err != nil {
			var fault *domain.Error
			if !errors.As(err, &fault) || fault.Status != http.StatusNotFound {
				t.Fatal(err)
			}
			entry, err = repo.CreateSkillEntry(ctx, domain.SkillCatalogEntry{
				EntryID: file.SkillID, Kind: "skill", Name: file.SkillID, Summary: "Official legacy fixture", Description: "Official legacy fixture", Category: "Validation", Visibility: "draft",
			}, operator, operatorOrg)
			if err != nil {
				t.Fatal(err)
			}
		}
		if file.SkillID == artifact || file.SkillID == project {
			entry.Visibility = "listed"
			if _, err = repo.UpdateSkillEntryCAS(ctx, entry.EntryID, entry.Revision, entry, operator, operatorOrg); err != nil {
				t.Fatal(err)
			}
		}
	}
	specialistEntry := domain.SkillCatalogEntry{EntryID: specialist, Kind: "skill", Name: specialist, Summary: "Official input validation", Description: "Official input validation", Category: "Validation", Visibility: "listed"}
	if _, err := repo.CreateSkillEntry(ctx, specialistEntry, operator, operatorOrg); err != nil {
		t.Fatal(err)
	}

	svc := control.NewService(repo)
	svc.SetSkillSource(source)
	server := httptest.NewUnstartedServer(httpapi.New(config.Config{
		Environment: "test", TrustAuthHeaders: true, CatalogUpdatePreview: true, SkillVersions: true,
	}, svc, slog.New(slog.NewTextHandler(io.Discard, nil))))
	throughHub := os.Getenv("CONTROL_SKILL_VERSION_HUB_GATEWAY") == "true"
	if browserFixture && !throughHub {
		t.Fatal("browser fixture requires a real Hub gateway")
	}
	if throughHub {
		if err := server.Listener.Close(); err != nil {
			t.Fatal(err)
		}
		server.Listener, err = net.Listen("tcp4", "127.0.0.1:8080")
		if err != nil {
			t.Fatal(err)
		}
	}
	server.Start()
	t.Cleanup(server.Close)
	token, err := svc.CreateMCPToken(ctx, operator, control.CreateMCPTokenInput{Name: "Official input validation", Purpose: "skill_publish"})
	if err != nil {
		t.Fatal(err)
	}
	const hub = "http://127.0.0.1:8087"
	hubClient := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	postHub := func(path, secret, name string, arguments any) *http.Response {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": arguments}})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, hub+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+secret)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		response, err := hubClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	callResult := func(name string, arguments any) toolResult {
		t.Helper()
		if !throughHub {
			return skillCall(t, server, token.Secret, name, arguments)
		}
		return readSkillToolResult(t, name, postHub("/skill-publishing/mcp", token.Secret, name, arguments))
	}
	if throughHub {
		// nginx startup is independently checked by the Job. This round trip
		// records that the bearer path reached the running Control instance.
		var result struct{ CurrentReleaseID string }
		resultEnvelope := callResult("skill_publish.list", map[string]string{})
		if resultEnvelope.IsError || json.Unmarshal(resultEnvelope.Content, &result) != nil || result.CurrentReleaseID != "" {
			t.Fatal("Hub skill publishing discovery did not reach fresh Control")
		}
		t.Log("actual Hub gateway verified at /skill-publishing/mcp")
	}
	call := func(name string, arguments any, target any) {
		t.Helper()
		response := callResult(name, arguments)
		if response.IsError || json.Unmarshal(response.Content, target) != nil {
			t.Fatalf("%s failed: %s", name, response.Content)
		}
	}
	register := func(input sourceInput, created bool) domain.SkillRelease {
		t.Helper()
		var result struct {
			Created bool
			Release domain.SkillRelease
		}
		call("skill_publish.register", map[string]string{"releaseId": input.id, "expectedArchiveSha256": input.digest}, &result)
		if result.Created != created || result.Release.ReleaseID != input.id || result.Release.ArchiveSHA256 != input.digest ||
			result.Release.Source == nil || result.Release.Source.Commit != input.commit {
			t.Fatalf("wrong source receipt for %s", input.id)
		}
		return result.Release
	}
	run := func(operation, id, requestID string, candidate any) domain.CatalogUpdate {
		t.Helper()
		var task domain.CatalogUpdate
		call("update_specialist.run", map[string]any{"operation": operation, "objectId": id, "requestId": requestID, "candidate": candidate}, &task)
		if task.ID == "" || task.Stage != domain.CatalogUpdateVerified {
			t.Fatalf("%s did not reach verified: %s", operation, task.Stage)
		}
		return task
	}
	versions := func(id string) domain.SkillVersionList {
		t.Helper()
		var state domain.SkillVersionList
		call("skill_publish.versions", map[string]string{"skillId": id}, &state)
		return state
	}
	get := func(subject, path string, status int) []byte {
		t.Helper()
		return expectStatus(t, requestWithHeaders(t, server, http.MethodGet, path, nil, map[string]string{"X-VF-Login-Subject": subject}), status)
	}

	register(legacySource, true)
	run("skill.publish", legacy, "official-input-legacy-publish", map[string]string{"archiveSha256": legacySource.digest, "currentReleaseId": ""})
	const legacyURL = "/api/control/market/skill-releases/" + legacy + "/files/Install.md"
	beforeGuide := skillsourcetest.SHA256(get(member, legacyURL, http.StatusOK))
	prepared, err := repo.PrepareSkillVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ActivateSkillVersions(ctx, prepared.BaselineSHA256, true); err != nil {
		t.Fatal(err)
	}
	legacyList := versions(artifact)
	if len(legacyList.Items) != 1 || legacyList.Pointer.Current == nil || legacyList.Pointer.Current.LegacyReleaseID != legacy {
		t.Fatal("legacy current pointer missing")
	}
	const projectPlan = "/api/control/market/skills/" + project + "/install-plan"
	const fixedProjectPlan = "/api/control/market/skills/" + project + "/legacy/" + legacy + "/install-plan"
	checkProjectPlan := func(path string) string {
		t.Helper()
		var plan domain.SkillInstallPlan
		if err := json.Unmarshal(get(member, path, http.StatusOK), &plan); err != nil || !plan.Available || plan.ClosureSHA256 == "" ||
			plan.Root == nil || plan.Root.SkillID != project || plan.Root.LegacyReleaseID != legacy || len(plan.Packages) != 2 {
			t.Fatal("ordinary member legacy Project install plan is incomplete")
		}
		for i, id := range []string{artifact, project} {
			pkg := plan.Packages[i]
			name := id + ".zip"
			if pkg.Ref.SkillID != id || pkg.Ref.LegacyReleaseID != legacy || pkg.Ref.PackageVersion != "" ||
				pkg.Ref.SHA256 != legacyFiles[name].SHA256 || len(pkg.Files) != len(pkg.FileURLs) ||
				pkg.FileURLs[name] == "" || pkg.FileURLs["Install.md"] == "" {
				t.Fatalf("Project closure no longer pins legacy %s", id)
			}
			for _, file := range pkg.Files {
				want, ok := legacyFiles[file.Name]
				if !ok || file.SHA256 != want.SHA256 || pkg.FileURLs[file.Name] != "/api/control/market/skill-releases/"+legacy+"/files/"+file.Name ||
					skillsourcetest.SHA256(get(member, pkg.FileURLs[file.Name], http.StatusOK)) != want.SHA256 {
					t.Fatalf("legacy download drift: %s", file.Name)
				}
			}
			t.Logf("member Project closure release=%s skill=%s packageSha256=%s guideSha256=%s", legacy, id, pkg.Ref.SHA256, legacyFiles["Install.md"].SHA256)
		}
		return plan.ClosureSHA256
	}
	closure := checkProjectPlan(projectPlan)
	if checkProjectPlan(fixedProjectPlan) != closure {
		t.Fatal("current and fixed legacy Project closure differ")
	}

	publish := func(id string, input sourceInput) domain.CatalogUpdate {
		t.Helper()
		before := versions(id).Pointer
		registered := register(input, true).Version
		if registered == nil || registered.Ref.SkillID != id || registered.Ref.PackageVersion != version || len(registered.Dependencies) != 0 {
			t.Fatalf("unexpected registered package for %s", id)
		}
		register(input, false)
		expectToolError(t, callResult("skill_publish.register", map[string]string{
			"releaseId": input.id, "expectedArchiveSha256": strings.Repeat("0", 64),
		}), http.StatusConflict, "skill_version_conflict")
		if versions(id).Pointer.Revision != before.Revision {
			t.Fatal("registration moved a publication pointer")
		}
		var ready struct{ Ready bool }
		call("skill_publish.readiness", map[string]string{"releaseId": input.id}, &ready)
		if !ready.Ready {
			t.Fatalf("%s is not ready", id)
		}
		task := run("skill.version.publish", id, "official-input-publish-"+id, domain.SkillVersionOperation{
			PackageVersion: version, ExpectedRevision: &before.Revision, ContentSHA256: registered.ContentSHA256,
			ReleaseID: input.id, ArchiveSHA256: input.digest,
		})
		after := versions(id).Pointer
		if after.Current == nil || *after.Current != registered.Ref || after.Revision != before.Revision+1 {
			t.Fatalf("published pointer differs for %s", id)
		}
		path := "/api/control/market/skills/" + id + "/versions/" + version + "/install-plan"
		var plan domain.SkillInstallPlan
		if err := json.Unmarshal(get(member, path, http.StatusOK), &plan); err != nil || !plan.Available ||
			plan.Root == nil || *plan.Root != registered.Ref || len(plan.Packages) != 1 {
			t.Fatalf("invalid member install plan for %s", id)
		}
		pkg := plan.Packages[0]
		if len(pkg.Files) < 2 || len(pkg.FileURLs) != len(pkg.Files) {
			t.Fatalf("missing install files for %s", id)
		}
		for _, file := range pkg.Files {
			data := get(member, pkg.FileURLs[file.Name], http.StatusOK)
			if skillsourcetest.SHA256(data) != file.SHA256 {
				t.Fatalf("download digest differed for %s", file.Name)
			}
			t.Logf("%s version=%s file=%s sha256=%s", id, version, file.Name, file.SHA256)
		}
		get(member, "/api/control/market/skill-releases/"+input.id+"/files/Install.md", http.StatusNotFound)
		get(member, "/api/control/ops/v2/skills/"+id+"/versions", http.StatusForbidden)
		t.Logf("%s version=%s release=%s task=%s pointerRevision=%d dependencies=%d", id, version, input.id, task.ID, after.Revision, len(registered.Dependencies))
		return task
	}
	artifactTask := publish(artifact, artifactSource)
	if checkProjectPlan(projectPlan) != closure || checkProjectPlan(fixedProjectPlan) != closure {
		t.Fatal("Artifact upgrade changed the fixed Project dependency closure")
	}
	entry, err := repo.SkillEntry(ctx, artifact)
	if err != nil {
		t.Fatal(err)
	}
	entry.Visibility = "hidden"
	entry, err = repo.UpdateSkillEntryCAS(ctx, artifact, entry.Revision, entry, operator, operatorOrg)
	if err != nil {
		t.Fatal(err)
	}
	if response := get(member, projectPlan, http.StatusForbidden); !bytes.Contains(response, []byte("skill_download_forbidden")) {
		t.Fatal("hidden Artifact dependency did not produce the download permission error")
	}
	get("", fixedProjectPlan, http.StatusUnauthorized)
	entry.Visibility = "listed"
	if _, err := repo.UpdateSkillEntryCAS(ctx, artifact, entry.Revision, entry, operator, operatorOrg); err != nil {
		t.Fatal(err)
	}
	if checkProjectPlan(projectPlan) != closure {
		t.Fatal("restoring Artifact visibility changed the Project dependency closure")
	}
	specialistBefore := versions(specialist).Pointer
	publish(specialist, specialistSource)
	if browserFixture {
		// Keep the exact live installation plans available to the private browser
		// check. The runner releases the fixture so the regular rollback can run.
		if err := os.WriteFile("/state/catalog-ready", []byte(version+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		validSubject := regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$")
		memberBound := false
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				t.Fatal("browser fixture was not released before timeout")
			case <-ticker.C:
				if browserMember && !memberBound {
					data, err := os.ReadFile("/state/member-subject")
					if err == nil && len(data) > 0 {
						subject := strings.TrimSpace(string(data))
						if !validSubject.MatchString(subject) || subject == member || subject == operator {
							t.Fatal("unexpected isolated Login subject")
						}
						if _, err := repo.BindLoginUser(ctx, memberOrg, subject, "skill-browser-member@example.invalid", "成员"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile("/state/member-ready", []byte("member\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						memberBound = true
					} else if err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
				_, err := os.Stat("/state/browser-finished")
				if err == nil {
					waiting = false
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		}
	}
	current := versions(artifact).Pointer
	rollback := run("skill.version.rollback", artifact, "official-input-rollback-artifact", domain.SkillVersionOperation{
		LegacyReleaseID: legacy, ExpectedRevision: &current.Revision, ContentSHA256: legacyList.Items[0].ContentSHA256,
	})
	after := versions(artifact).Pointer
	retained := versions(specialist).Pointer
	if after.Current == nil || *after.Current != *legacyList.Pointer.Current || after.Revision != current.Revision+1 ||
		retained.Current == nil || retained.Current.PackageVersion != version || retained.Revision != specialistBefore.Revision+1 {
		t.Fatal("rollback pointer or unrelated specialist changed unexpectedly")
	}
	var resumed domain.CatalogUpdate
	call("update_specialist.resume", map[string]string{"taskId": artifactTask.ID}, &resumed)
	replayed := run(artifactTask.Operation, artifact, artifactTask.RequestID, artifactTask.Candidate)
	if resumed.ID != artifactTask.ID || resumed.Stage != domain.CatalogUpdateVerified || replayed.ID != artifactTask.ID ||
		len(artifactTask.Receipt) == 0 || !bytes.Equal(resumed.Receipt, artifactTask.Receipt) || !bytes.Equal(replayed.Receipt, artifactTask.Receipt) ||
		versions(artifact).Pointer.Revision != after.Revision ||
		skillsourcetest.SHA256(get(member, legacyURL, http.StatusOK)) != beforeGuide {
		t.Fatal("resume mutated the pointer or historical guide")
	}
	t.Logf("artifact legacy=%s rollbackTask=%s originalTask=%s pointerRevision=%d historicGuideSha256=%s", legacy, rollback.ID, resumed.ID, after.Revision, beforeGuide)
	if throughHub {
		t.Run("application and model operations through Hub", func(t *testing.T) {
			verifyOfficialInputHubDomains(t, ctx, repo, svc, operator, operatorOrg, member, specialist, postHub)
		})
	}
}
