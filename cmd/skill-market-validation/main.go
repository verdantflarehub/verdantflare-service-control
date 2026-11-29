// skill-market-validation is a reusable, non-production acceptance driver.
// It runs outside the measured Control container and never reads production credentials.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

const dbName = "control_skill_market_test"
const testDSN = "postgres://postgres@127.0.0.1:5432/control_skill_market_test?sslmode=disable"
const subject = "fixture-ops"
const baseURL = "http://127.0.0.1:8080"
const sourceRepo = "verdantflarehub/verdantflare-skills"
const commit = "cccccccccccccccccccccccccccccccccccccccc"

func main() {
	mode := flag.String("mode", "run", "prepare-db, wait, or run")
	flag.Parse()
	if *mode == "wait" {
		if err := waitControl(3 * time.Second); err != nil {
			os.Exit(1)
		}
		return
	}
	dsn := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if dsn != testDSN {
		fmt.Println(`{"passed":false,"error":"refusing non-loopback disposable test database"}`)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	defer cancel()
	if *mode == "prepare-db" {
		if err := prepare(ctx, dsn); err != nil {
			fmt.Println("disposable database preparation failed")
			os.Exit(1)
		}
		return
	}
	if *mode != "run" {
		os.Exit(2)
	}
	d := &driver{ctx: ctx, dsn: dsn, client: &http.Client{Timeout: 65 * time.Second}}
	err := d.run()
	result := map[string]any{"schemaVersion": 1, "scope": "isolated-center-backend; not production identity or UI acceptance", "passed": err == nil, "checks": d.checks, "controlPeakRSSKiB": d.peakRSS.Load(), "controlMemoryLimitMiB": 256}
	if err != nil {
		result["error"] = err.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(result)
	if err != nil {
		os.Exit(1)
	}
}

func prepare(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return err
	}
	files, err := filepath.Glob("/migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	if len(files) != 15 {
		return errors.New("expected fixed 15 migrations")
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, string(raw)); err != nil {
			return fmt.Errorf("migration %s failed", filepath.Base(name))
		}
	}
	r, err := store.OpenPostgres(dsn, 2, 1, time.Now())
	if err != nil {
		return err
	}
	defer r.Close()
	var raw []byte
	if err := db.QueryRowContext(ctx, "SELECT state FROM control_repository_state WHERE singleton=TRUE").Scan(&raw); err != nil {
		return err
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	users := map[string]domain.CenterUser{}
	orgs := map[string]domain.Organization{}
	for _, id := range []string{"org_verdantflare", "org_other", "org_frozen"} {
		orgs[id] = domain.Organization{OrganizationID: id, Name: "isolated fixture", Status: "正常", EntitlementVersion: 1}
	}
	frozen := orgs["org_frozen"]
	frozen.Status = "冻结"
	orgs["org_frozen"] = frozen
	for _, f := range []struct {
		id, org, status string
		roles           []string
	}{
		{subject, "org_verdantflare", "正常", []string{"organization_admin", "skill_ops_admin", "app_ops_admin", "api_ops_admin", "customer_success_admin"}},
		{"fixture-member", "org_verdantflare", "正常", []string{"member"}}, {"fixture-other", "org_other", "正常", []string{"member"}},
		{"fixture-frozen", "org_frozen", "正常", []string{"skill_ops_admin"}}, {"fixture-disabled", "org_verdantflare", "停用", []string{"member"}},
		{"fixture-app", "org_verdantflare", "正常", []string{"app_ops_admin"}}, {"fixture-waiting", "", "", nil},
	} {
		user := domain.CenterUser{CenterUserID: f.id, LoginSubject: f.id, DisplayName: f.id, Email: f.id + "@example.invalid", ActiveOrganizationID: f.org}
		if f.org != "" {
			user.Memberships = []domain.Membership{{OrganizationID: f.org, Roles: f.roles, Status: f.status}}
		}
		users[f.id] = user
	}
	state["users"], _ = json.Marshal(users)
	state["organizations"], _ = json.Marshal(orgs)
	raw, err = json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "UPDATE control_repository_state SET state=$1 WHERE singleton=TRUE", raw)
	return err
}

func waitControl(limit time.Duration) error {
	client := &http.Client{Timeout: time.Second}
	until := time.Now().Add(limit)
	for time.Now().Before(until) {
		res, err := client.Get(baseURL + "/healthz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("control not ready")
}

type driver struct {
	ctx       context.Context
	dsn       string
	client    *http.Client
	token     string
	checks    []map[string]any
	peakRSS   atomic.Int64
	metricErr chan error
	source    *fakeSource
}

func (d *driver) record(name string, value any) {
	d.checks = append(d.checks, map[string]any{"name": name, "value": value})
}
func (d *driver) request(who, method, path string, body any, expected int) ([]byte, error) {
	if err := d.measurementError(); err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	r, err := http.NewRequestWithContext(d.ctx, method, baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	if who != "" {
		r.Header.Set("X-VF-Login-Subject", who)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := d.client.Do(r)
	if err != nil {
		return nil, errors.New("control request failed")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, errors.New("response incomplete")
	}
	if res.StatusCode != expected {
		return nil, fmt.Errorf("%s %s status=%d expected=%d", method, path, res.StatusCode, expected)
	}
	return raw, nil
}
func (d *driver) tool(name string, args any, expected int) (json.RawMessage, error) {
	if err := d.measurementError(); err != nil {
		return nil, err
	}
	if values, ok := args.(map[string]any); ok && name != "list" {
		filtered := map[string]any{"releaseId": values["releaseId"]}
		if name == "register" || name == "publish" || name == "withdraw" {
			filtered["expectedArchiveSha256"] = values["expectedArchiveSha256"]
		}
		if name == "withdraw" {
			filtered["reason"] = values["reason"]
		}
		args = filtered
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "skill_publish." + name, "arguments": args}})
	r, _ := http.NewRequestWithContext(d.ctx, "POST", baseURL+"/api/control/skill-publishing/mcp", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+d.token)
	res, err := d.client.Do(r)
	if err != nil {
		return nil, errors.New("MCP transport failed")
	}
	defer res.Body.Close()
	var env struct {
		Result struct {
			IsError bool            `json:"isError"`
			Content json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&env) != nil {
		return nil, fmt.Errorf("MCP %s transport status=%d", name, res.StatusCode)
	}
	got := 200
	if env.Result.IsError {
		var e struct {
			Status int `json:"status"`
		}
		_ = json.Unmarshal(env.Result.Content, &e)
		got = e.Status
	}
	if got != expected {
		return nil, fmt.Errorf("MCP %s status=%d expected=%d", name, got, expected)
	}
	return env.Result.Content, nil
}
func args(id, digest string) map[string]any {
	return map[string]any{"releaseId": id, "expectedArchiveSha256": digest, "reason": "isolated validation"}
}

func (d *driver) run() error {
	d.source = &fakeSource{items: map[string]*fixture{}, assets: map[string]*fixture{}}
	listener, err := net.Listen("tcp", "127.0.0.1:8081")
	if err != nil {
		return errors.New("isolated source listener unavailable")
	}
	defer listener.Close()
	go http.Serve(listener, d.source)
	if err := waitControl(20 * time.Second); err != nil {
		return err
	}
	raw, err := d.request(subject, "POST", "/api/control/settings/mcp-tokens", map[string]any{"name": "isolated validation", "purpose": "skill_publish", "expiresInDays": 1}, 201)
	if err != nil {
		return err
	}
	var token struct {
		Secret string `json:"secret"`
	}
	if json.Unmarshal(raw, &token) != nil || token.Secret == "" {
		return errors.New("test token creation failed")
	}
	d.token = token.Secret
	// The measured process is separate from fixture generation and the database.
	identity, err := controlIdentity()
	if err != nil {
		return err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	d.metricErr = make(chan error, 1)
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				n, err := sampleControl(identity)
				if err != nil {
					d.metricErr <- err
					return
				}
				if n > d.peakRSS.Load() {
					d.peakRSS.Store(n)
				}
			case <-stop:
				return
			}
		}
	}()
	defer func() { close(stop); <-done }()
	if err = d.history(); err != nil {
		return err
	}
	output, err := exec.CommandContext(d.ctx, "/store.test", "-test.v", "-test.run", "^TestSkill(ReleaseSurvivesPostgresReopen|EntrySurvivesLegacyAggregateWrite)$").CombinedOutput()
	if err != nil || bytes.Contains(output, []byte("--- SKIP")) || !bytes.Contains(output, []byte("--- PASS: TestSkillReleaseSurvivesPostgresReopen")) || !bytes.Contains(output, []byte("--- PASS: TestSkillEntrySurvivesLegacyAggregateWrite")) {
		return errors.New("real Postgres reopen test failed or skipped")
	}
	d.record("real-postgres-test-exit", 0)
	d.record("real-postgres-test-output-sha256", hash(output))
	d.record("real-postgres-tested-cases", []string{"TestSkillReleaseSurvivesPostgresReopen", "TestSkillEntrySurvivesLegacyAggregateWrite"})
	for _, mode := range []string{"outer", "expanded"} {
		for i := 0; i < 10; i++ {
			id := fmt.Sprintf("0.1.%d-%s", i, mode)
			f, err := buildFixture(id, mode)
			if err != nil {
				return err
			}
			d.source.put(f)
			for _, step := range []string{"register", "readiness", "publish", "withdraw"} {
				a := args(id, f.digest)
				if _, err = d.tool(step, a, 200); err != nil {
					return err
				}
			}
			d.source.drop(id)
			d.record("lifecycle-"+mode, id)
		}
	}
	large, err := buildFixture("0.2.0-slow", "outer")
	if err != nil {
		return err
	}
	d.source.put(large)
	for _, step := range []string{"register", "publish"} {
		if _, err = d.tool(step, args(large.id, large.digest), 200); err != nil {
			return err
		}
	}
	if err = d.permissions(large); err != nil {
		return err
	}
	if err = d.faultsAndWriteGuards(large); err != nil {
		return err
	}
	if err = d.slow(large, false); err != nil {
		return err
	}
	if err = d.slow(large, true); err != nil {
		return err
	}
	if _, err = d.tool("withdraw", args(large.id, large.digest), 200); err != nil {
		return err
	}
	n, err := sampleControl(identity)
	if err != nil {
		return err
	}
	if err = d.measurementError(); err != nil {
		return err
	}
	if n > d.peakRSS.Load() {
		d.peakRSS.Store(n)
	}
	if d.peakRSS.Load() <= 0 {
		return errors.New("Control RSS evidence unavailable")
	}
	if d.peakRSS.Load() > 192*1024 {
		return fmt.Errorf("Control peak RSS %d KiB exceeds 192 MiB", d.peakRSS.Load())
	}
	d.record("rss-threshold", "<=192MiB; actual /proc Control VmHWM")
	return nil
}

func (d *driver) measurementError() error {
	if d.metricErr == nil {
		return nil
	}
	select {
	case err := <-d.metricErr:
		return err
	default:
		return nil
	}
}

func (d *driver) history() error {
	for _, id := range []string{"0.0.1-base", "0.0.2-next"} {
		f, _ := buildFixture(id, "small")
		d.source.put(f)
		for _, step := range []string{"register", "publish"} {
			if _, err := d.tool(step, args(id, f.digest), 200); err != nil {
				return err
			}
		}
	}
	f := d.source.get("0.0.2-next")
	if _, err := d.tool("withdraw", args(f.id, f.digest), 200); err != nil {
		return err
	}
	for i := 0; i < 60; i++ {
		f, _ := buildFixture(fmt.Sprintf("0.0.3-candidate-%d", i), "small")
		d.source.put(f)
		if _, err := d.tool("register", args(f.id, f.digest), 200); err != nil {
			return err
		}
	}
	raw, err := d.tool("list", map[string]any{}, 200)
	if err != nil {
		return err
	}
	var list struct {
		Items   []domain.SkillRelease `json:"items"`
		Current string                `json:"currentReleaseId"`
	}
	if json.Unmarshal(raw, &list) != nil || len(list.Items) != 51 || list.Current != "0.0.1-base" {
		return errors.New("60-candidate current/list mismatch")
	}
	r, err := store.OpenPostgres(d.dsn, 2, 1, time.Now())
	if err != nil {
		return err
	}
	v, found, err := r.CurrentSkillRelease(d.ctx)
	r.Close()
	if err != nil || !found || v.ReleaseID != "0.0.1-base" {
		return errors.New("Postgres reopen current mismatch")
	}
	if _, err = d.request("fixture-member", "GET", "/api/control/market/skill-releases/0.0.1-base/files/verdantflare-artifact.zip", nil, 200); err != nil {
		return err
	}
	if _, err = d.request("fixture-member", "GET", "/api/control/market/skill-releases/0.0.2-next/files/verdantflare-artifact.zip", nil, 410); err != nil {
		return err
	}
	d.record("postgres-60-candidates-and-reopen", true)
	d.record("two-version-withdraw-fallback", true)
	return nil
}

func (d *driver) permissions(f *fixture) error {
	path := "/api/control/market/skill-releases/" + f.id + "/files/verdantflare-artifact.zip"
	for _, row := range []struct {
		who    string
		status int
	}{{"fixture-member", 200}, {"fixture-other", 200}, {"fixture-waiting", 403}, {"fixture-frozen", 403}, {"fixture-disabled", 403}, {"", 401}} {
		raw, err := d.request(row.who, "GET", path, nil, row.status)
		if err != nil {
			return err
		}
		if row.status == 200 && hash(raw) != f.packageSHA {
			return errors.New("download digest mismatch")
		}
	}
	for _, who := range []string{"fixture-member", "fixture-app", "fixture-frozen", "fixture-waiting"} {
		if _, err := d.request(who, "POST", "/api/control/settings/mcp-tokens", map[string]any{"name": "denied", "purpose": "skill_publish", "expiresInDays": 1}, 403); err != nil {
			return err
		}
		if _, err := d.request(who, "POST", "/api/control/ops/v2/skill-releases/"+f.id+"/publish", map[string]any{"expectedArchiveSha256": f.digest}, 403); err != nil {
			return err
		}
	}
	r, _ := http.NewRequestWithContext(d.ctx, "GET", baseURL+path, nil)
	r.Header.Set("X-VF-Login-Subject", "fixture-member")
	r.Header.Set("Range", "bytes=0-3")
	res, err := d.client.Do(r)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != 416 {
		return errors.New("range not refused")
	}
	d.record("isolated-role-and-download-matrix", true)
	return nil
}

func (d *driver) faultsAndWriteGuards(f *fixture) error {
	path := "/api/control/ops/v2/skill-releases/" + f.id + "/publish"
	for _, row := range []struct {
		media, origin, body string
		status              int
	}{
		{"text/plain", "", `{}`, 415}, {"application/json", "https://attacker.invalid", `{}`, 403},
		{"application/json", "null", `{}`, 403}, {"application/json", "", "", 400}, {"application/json", "", "null", 400},
		{"application/json", "", `{} {}`, 400}, {"application/json", "", `{}x`, 400}, {"application/json", "", `{}`, 400},
	} {
		r, _ := http.NewRequestWithContext(d.ctx, "POST", baseURL+path, strings.NewReader(row.body))
		r.Header.Set("X-VF-Login-Subject", subject)
		r.Header.Set("Content-Type", row.media)
		if row.origin != "" {
			r.Header.Set("Origin", row.origin)
		}
		res, err := d.client.Do(r)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != row.status {
			return fmt.Errorf("write guard status=%d expected=%d", res.StatusCode, row.status)
		}
	}
	db, err := sql.Open("pgx", d.dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	var audits int
	if err = db.QueryRowContext(d.ctx, "SELECT count(*) FROM control_skill_release_audit WHERE release_id=$1 AND action='download'", f.id).Scan(&audits); err != nil || audits < 2 {
		return errors.New("real download audit missing")
	}
	_, err = db.ExecContext(d.ctx, `CREATE FUNCTION validation_reject_download() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='download' THEN RAISE EXCEPTION 'isolated audit fault'; END IF; RETURN NEW; END $$; CREATE TRIGGER validation_reject_download BEFORE INSERT ON control_skill_release_audit FOR EACH ROW EXECUTE FUNCTION validation_reject_download()`)
	if err != nil {
		return errors.New("test audit fault setup failed")
	}
	file := "/api/control/market/skill-releases/" + f.id + "/files/verdantflare-artifact.zip"
	_, auditErr := d.request("fixture-member", "GET", file, nil, 503)
	_, cleanupErr := db.ExecContext(d.ctx, `DROP TRIGGER validation_reject_download ON control_skill_release_audit; DROP FUNCTION validation_reject_download()`)
	if auditErr != nil {
		return auditErr
	}
	if cleanupErr != nil {
		return errors.New("test audit fault cleanup failed")
	}
	var data []byte
	if err = db.QueryRowContext(d.ctx, "SELECT data FROM control_skill_release_file WHERE release_id=$1 AND name='verdantflare-artifact.zip'", f.id).Scan(&data); err != nil {
		return err
	}
	if _, err = db.ExecContext(d.ctx, "UPDATE control_skill_release_file SET data=$2 WHERE release_id=$1 AND name='verdantflare-artifact.zip'", f.id, []byte("corrupted fixture")); err != nil {
		return err
	}
	_, corruptErr := d.request("fixture-member", "GET", file, nil, 502)
	_, restoreErr := db.ExecContext(d.ctx, "UPDATE control_skill_release_file SET data=$2 WHERE release_id=$1 AND name='verdantflare-artifact.zip'", f.id, data)
	if corruptErr != nil {
		return corruptErr
	}
	if restoreErr != nil {
		return restoreErr
	}
	d.record("browser-json-origin-digest-guards", true)
	d.record("real-postgres-audit-and-503-fault", true)
	d.record("corrupt-bytes-502-and-restore", true)
	return nil
}

func (d *driver) slow(f *fixture, over bool) error {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:8080", 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	tcp := conn.(*net.TCPConn)
	window := 64 * 1024
	if over {
		window = 4096
	}
	if err = tcp.SetReadBuffer(window); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(85 * time.Second))
	path := "/api/control/market/skill-releases/" + f.id + "/files/verdantflare-artifact.zip"
	_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nX-VF-Login-Subject: fixture-member\r\nConnection: close\r\n\r\n", path)
	if err != nil {
		return err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength != int64(f.packageSize) || res.Header.Get("X-Content-SHA256") != f.packageSHA || res.Header.Get("Cache-Control") != "private, no-store" || !strings.Contains(res.Header.Get("Content-Disposition"), "attachment;") {
		return errors.New("download response headers mismatch")
	}
	if _, err = d.tool("readiness", map[string]any{"releaseId": f.id}, 429); err != nil {
		return err
	}
	if _, err = d.tool("list", map[string]any{}, 200); err != nil {
		return err
	}
	started := time.Now()
	if over {
		time.Sleep(59 * time.Second)
		if _, err = d.tool("readiness", map[string]any{"releaseId": f.id}, 200); err != nil {
			return errors.New("55-second deadline did not release lease")
		}
		n, err := io.Copy(io.Discard, res.Body)
		if err == nil || n >= res.ContentLength {
			return errors.New("over-deadline stalled connection delivered complete file")
		}
		d.record("download-over-55s", map[string]any{"seconds": time.Since(started).Seconds(), "received": n, "expected": res.ContentLength})
		return nil
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	var n int64
	serverHeldAfter16 := false
	for {
		count, e := io.ReadFull(res.Body, buf)
		if count > 0 {
			h.Write(buf[:count])
			n += int64(count)
			time.Sleep(140 * time.Millisecond)
		}
		if !serverHeldAfter16 && time.Since(started) >= 17*time.Second {
			if _, err = d.tool("readiness", map[string]any{"releaseId": f.id}, 429); err != nil {
				return errors.New("server finished writing before the cross-15s probe")
			}
			serverHeldAfter16 = true
		}
		if e == io.EOF || e == io.ErrUnexpectedEOF {
			break
		}
		if e != nil {
			return errors.New("under-deadline slow download truncated")
		}
	}
	elapsed := time.Since(started)
	if !serverHeldAfter16 || elapsed <= 15*time.Second || elapsed >= 55*time.Second || n != res.ContentLength || hex.EncodeToString(h.Sum(nil)) != f.packageSHA {
		return fmt.Errorf("slow download boundary mismatch: %.2fs bytes=%d", elapsed.Seconds(), n)
	}
	d.record("download-between-15-and-55s", map[string]any{"seconds": elapsed.Seconds(), "serverLeaseHeldAfter16s": serverHeldAfter16})
	return nil
}

func controlIdentity() (string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "", errors.New("process inventory unreadable")
	}
	identity := ""
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if string(raw) == "/control\x00" {
			if identity != "" {
				return "", errors.New("multiple measured Control processes")
			}
			stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
			if err != nil {
				return "", errors.New("Control identity unreadable")
			}
			_, tail, ok := strings.Cut(string(stat), ")")
			fields := strings.Fields(tail)
			if !ok || len(fields) < 20 {
				return "", errors.New("Control identity malformed")
			}
			identity = e.Name() + ":" + fields[19]
		}
	}
	if identity == "" {
		return "", errors.New("measured Control process unavailable")
	}
	return identity, nil
}
func sampleControl(expected string) (int64, error) {
	actual, err := controlIdentity()
	if err != nil {
		return 0, err
	}
	if actual != expected {
		return 0, errors.New("Control restarted during measurement")
	}
	pid, _, _ := strings.Cut(expected, ":")
	raw, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return 0, errors.New("Control RSS unreadable")
	}
	var max int64
	count := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmHWM:") || strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[2] == "kB" {
				n, err := strconv.ParseInt(fields[1], 10, 64)
				if err != nil || n <= 0 {
					return 0, errors.New("invalid RSS sample")
				}
				count++
				if n > max {
					max = n
				}
			}
		}
	}
	if count != 2 {
		return 0, errors.New("incomplete Control RSS evidence")
	}
	return max, nil
}

type fixture struct {
	id, digest, packageSHA string
	archive                []byte
	packageSize            int
}

func hash(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func j(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
func zipped(files map[string][]byte, method uint16) []byte {
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		entry, err := w.CreateHeader(&zip.FileHeader{Name: k, Method: method})
		if err != nil {
			panic(err)
		}
		if _, err = entry.Write(files[k]); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return out.Bytes()
}
func buildFixture(id, mode string) (*fixture, error) {
	const skill = "verdantflare-artifact"
	files := map[string][]byte{skill + "/SKILL.md": []byte("# Artifact\n")}
	method := uint16(zip.Store)
	if mode == "outer" {
		files[skill+"/payload.bin"] = nil
		size := 16<<20 - len(zipped(files, method))
		files[skill+"/payload.bin"] = make([]byte, size)
	}
	if mode == "expanded" {
		method = zip.Deflate
		for i := 0; i < 4; i++ {
			size := 16 << 20
			if i == 0 {
				size -= len(files[skill+"/SKILL.md"])
			}
			files[fmt.Sprintf("%s/payload-%d.bin", skill, i)] = make([]byte, size)
		}
	}
	packages := map[string]map[string][]byte{skill: files}
	project := "verdantflare-project"
	if mode == "outer" {
		packages[project] = map[string][]byte{project + "/SKILL.md": []byte("# Project\n"), project + "/payload.bin": make([]byte, 15<<20)}
	}
	for attempt := 0; attempt < 5; attempt++ {
		archive, pkg := fixtureArchive(id, packages, method)
		if mode != "outer" || len(archive) == 32<<20 {
			return &fixture{id: id, digest: hash(archive), archive: archive, packageSHA: hash(pkg), packageSize: len(pkg)}, nil
		}
		// All boundary bytes belong to real parsed/persisted packages. Account
		// for size-field digit changes by rebuilding, never by ignored padding.
		size := len(packages[project][project+"/payload.bin"]) + (32<<20 - len(archive))
		if size <= 0 || size > 16<<20 {
			return nil, errors.New("invalid parsed boundary fixture")
		}
		packages[project][project+"/payload.bin"] = make([]byte, size)
	}
	return nil, errors.New("outer fixture did not converge to exactly 32MiB")
}

func fixtureArchive(id string, packages map[string]map[string][]byte, method uint16) ([]byte, []byte) {
	outer := map[string][]byte{}
	records := []any{}
	var primary []byte
	ids := make([]string, 0, len(packages))
	for name := range packages {
		ids = append(ids, name)
	}
	sort.Strings(ids)
	for _, skill := range ids {
		files := packages[skill]
		pkg := zipped(files, method)
		if skill == "verdantflare-artifact" {
			primary = pkg
		}
		manifestFiles := []map[string]any{}
		keys := make([]string, 0, len(files))
		for k := range files {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			manifestFiles = append(manifestFiles, map[string]any{"path": k, "size": len(files[k]), "sha256": hash(files[k])})
		}
		fm := j(map[string]any{"skill_id": skill, "files": manifestFiles})
		requires := []string{}
		if skill == "verdantflare-project" {
			requires = []string{"verdantflare-artifact"}
		}
		records = append(records, map[string]any{"id": skill, "version": id, "requires": requires, "status": "assembled", "blockers": []string{}, "artifact": map[string]any{"path": "packages/" + skill + ".zip", "size": len(pkg), "sha256": hash(pkg), "file_manifest": "manifests/" + skill + ".json", "file_manifest_sha256": hash(fm)}})
		outer["candidate/packages/"+skill+".zip"], outer["candidate/manifests/"+skill+".json"] = pkg, fm
	}
	lock := j(map[string]any{"source_repository": map[string]any{"commit": commit, "dirty": false}})
	manifest := j(map[string]any{"schema_version": "vf.skills.handoff/v3", "release_id": id, "release_stage": "integration-candidate", "authentication": "unsigned", "source_lock_sha256": hash(lock), "packages": records})
	install := []byte("# Isolated validation fixture, not a customer release\n")
	outer["candidate/source-lock.json"], outer["candidate/release-manifest.json"] = lock, manifest
	outer["guides/Install.md"], outer["guides/USER-SKILLS.md"] = install, install
	outer["guides/guide-manifest.json"] = j(map[string]any{"release_id": id, "candidate_manifest_sha256": hash(manifest), "files": map[string]any{"Install.md": map[string]any{"size": len(install), "sha256": hash(install)}, "USER-SKILLS.md": map[string]any{"size": len(install), "sha256": hash(install)}}})
	return zipped(outer, zip.Store), primary
}

type fakeSource struct {
	mu     sync.Mutex
	items  map[string]*fixture
	assets map[string]*fixture
	next   int
}

func (f *fakeSource) put(v *fixture) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.items[v.id] = v
	f.assets[strconv.Itoa(f.next)] = v
}
func (f *fakeSource) get(id string) *fixture { f.mu.Lock(); defer f.mu.Unlock(); return f.items[id] }
func (f *fakeSource) drop(id string)         { f.mu.Lock(); defer f.mu.Unlock(); f.items[id].archive = nil }
func (f *fakeSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := "/repos/" + sourceRepo
	path := strings.TrimPrefix(r.URL.Path, prefix)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasPrefix(path, "/compare/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "behind"})
	case strings.HasPrefix(path, "/git/ref/tags/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"type": "commit", "sha": commit}})
	case strings.HasPrefix(path, "/releases/tags/"):
		id := strings.TrimPrefix(strings.TrimPrefix(path, "/releases/tags/"), "vf-hub-skill-input-")
		v := f.items[id]
		if v == nil {
			http.NotFound(w, r)
			return
		}
		asset := 0
		for k, item := range f.assets {
			if item == v {
				asset, _ = strconv.Atoi(k)
			}
		}
		tag := "vf-hub-skill-input-" + id
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7000 + asset, "tag_name": tag, "draft": false, "author": map[string]any{"login": "github-actions[bot]"}, "assets": []any{map[string]any{"id": asset, "name": tag + ".zip", "size": len(v.archive), "state": "uploaded", "uploader": map[string]any{"login": "github-actions[bot]"}}}})
	case strings.HasPrefix(path, "/releases/assets/"):
		v := f.assets[strings.TrimPrefix(path, "/releases/assets/")]
		if v == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(v.archive)
	default:
		http.NotFound(w, r)
	}
}
