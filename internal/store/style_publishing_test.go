package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestStylePostgres(t *testing.T) {
	raw := os.Getenv("STYLE_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("requires isolated STYLE_TEST_DATABASE_URL")
	}
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("requires test database")
	}
	db, e := sql.Open("pgx", raw)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET search_path TO pg_temp")
	exec("CREATE TEMP TABLE control_repository_state(singleton boolean)")
	exec("CREATE TEMP TABLE control_creative_resource(resource_id text,organization_id text,status text,media_type text,audience text,cover_item_id text)")
	exec("CREATE TEMP TABLE control_creative_resource_item(resource_id text,item_id text,image_sha256 text,media_role text,removed_at timestamp)")
	migration, e := os.ReadFile("../../migrations/postgres/026_style_publishing.sql")
	if e != nil {
		t.Fatal(e)
	}
	exec(string(migration))
	exec(string(migration))
	exec("INSERT INTO control_creative_resource VALUES ('r',$1,'active','image','hub_members','i')", domain.AssetOfficialOrganization)
	ref := domain.StyleImage{ResourceID: "r", ItemID: "i", SHA: strings.Repeat("a", 64)}
	exec("INSERT INTO control_creative_resource_item VALUES ('r','i',$1,'cover',NULL)", ref.SHA)
	d := domain.StyleDefinition{ID: "sample", Name: "test", Tags: []string{"warm"}, Version: "1", Summary: "text", Audience: "hub_members", Cover: ref, Shots: []domain.StyleShot{{ID: "01", Title: "A", Base: ref, Prompt: "prompt", Model: "ChatGPT"}}}
	p := Postgres{db: db}
	ctx := context.Background()
	op := func(name, key string, rev int64, fail bool) string {
		t.Helper()
		v, err := p.StyleOperation(ctx, "tester", name, domain.StyleCommand{ID: d.ID, RequestID: key, Revision: rev, Definition: &d})
		if (err != nil) != fail {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	read := func(want string) {
		t.Helper()
		v, err := p.MemberStyles(ctx, "member", domain.StyleCommand{ID: d.ID})
		if want == "" {
			if err == nil {
				t.Fatal("private style visible")
			}
			return
		}
		if err != nil || v.(domain.StyleDefinition).Name != want {
			t.Fatal(v, err)
		}
	}
	op("create", "a", 0, false)
	op("create", "a", 0, false)
	read("")
	d.Name = "changed"
	op("create", "a", 0, true)
	d.Name = "test"
	if !strings.Contains(op("readiness", "", 0, false), `"ready":true`) {
		t.Fatal("not ready")
	}
	op("publish", "b", 1, false)
	read("test")
	d.Name = "updated"
	op("update", "c", 2, false)
	read("test")
	op("update", "d", 2, true)
	op("publish", "e", 3, false)
	read("updated")
	exec("UPDATE control_creative_resource SET audience='vf_org'")
	read("")
	op("publish", "f", 4, true)
	exec("UPDATE control_creative_resource SET audience='hub_members'")
	read("updated")
	exec("UPDATE control_creative_resource_item SET removed_at=now()")
	read("")
	exec("UPDATE control_creative_resource_item SET removed_at=NULL")
	op("withdraw", "g", 4, false)
	read("")
	op("publish", "h", 5, false)
	read("updated")

	if path := os.Getenv("STYLE_TEST_DEFINITIONS"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var defs []domain.StyleDefinition
		if err = json.Unmarshal(data, &defs); err != nil {
			t.Fatal(err)
		}
		for _, def := range defs {
			d = def
			resources := map[string]bool{}
			seen := map[domain.StyleImage]bool{}
			for _, image := range d.Images() {
				if seen[image] {
					continue
				}
				seen[image] = true
				if !resources[image.ResourceID] {
					exec("INSERT INTO control_creative_resource VALUES ($1,$2,'active','image',$3,$4)", image.ResourceID, domain.AssetOfficialOrganization, d.Audience, image.ItemID)
					resources[image.ResourceID] = true
				}
				exec("INSERT INTO control_creative_resource_item VALUES ($1,$2,$3,'image_item',NULL)", image.ResourceID, image.ItemID, image.SHA)
			}
			op("create", d.ID+"-create", 0, false)
			op("publish", d.ID+"-publish", 1, false)
			read(d.Name)
			t.Log(d.ID, len(d.Shots), len(seen))
		}
	}
}
