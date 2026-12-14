package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type StyleStore interface {
	StyleOperation(context.Context, string, string, domain.StyleCommand) (any, error)
	MemberStyles(context.Context, string, domain.StyleCommand) (any, error)
}
type styleRecord struct {
	ID        string                 `json:"styleId"`
	Revision  int64                  `json:"revision"`
	Published int64                  `json:"publishedRevision"`
	Status    string                 `json:"status"`
	Draft     domain.StyleDefinition `json:"definition"`
}

func missingStyle() error            { return domain.NewError(404, "style_not_found", "风格不存在") }
func conflictStyle(msg string) error { return domain.NewError(409, "style_conflict", msg) }

// Check and lock live resources in a stable order before freezing a snapshot.
func styleIssues(ctx context.Context, tx *sql.Tx, d domain.StyleDefinition, lock bool) ([]string, error) {
	issues := d.Issues()
	if len(issues) > 0 {
		return issues, nil
	}
	data, err := json.Marshal(d.Images())
	if err != nil {
		return nil, err
	}
	q := `SELECT r.resource_id,i.item_id,i.image_sha256 FROM control_creative_resource r
 JOIN control_creative_resource_item i ON i.resource_id=r.resource_id
 JOIN jsonb_to_recordset($1::jsonb) AS x("resourceId" text,"itemId" text)
 ON r.resource_id=x."resourceId" AND i.item_id=x."itemId"
 WHERE r.organization_id=$2 AND r.status='active' AND r.media_type='image'
 AND (r.audience='hub_members' OR ($3='vf_org' AND r.audience='vf_org'))
 AND i.removed_at IS NULL AND (i.media_role='image_item' OR i.item_id=r.cover_item_id)
 ORDER BY r.resource_id,i.item_id`
	if lock {
		q += " FOR SHARE OF r,i"
	}
	rows, err := tx.QueryContext(ctx, q, string(data), domain.AssetOfficialOrganization, d.Audience)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[domain.StyleImage]bool{}
	for rows.Next() {
		var i domain.StyleImage
		if err = rows.Scan(&i.ResourceID, &i.ItemID, &i.SHA); err != nil {
			return nil, err
		}
		found[i] = true
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, i := range d.Images() {
		if !found[i] {
			issues = append(issues, "unavailable:"+i.ItemID)
		}
	}
	return issues, nil
}

func (p *Postgres) StyleOperation(ctx context.Context, actor, op string, c domain.StyleCommand) (any, error) {
	if op == "list" {
		rows, e := p.db.QueryContext(ctx, `SELECT style_id,revision,status,coalesce(draft->>'name',''),coalesce(published_revision,0) FROM control_style WHERE ($1='' OR status=$1) AND ($2='' OR strpos(lower(style_id||' '||coalesce(draft->>'name','')),lower($2))>0) ORDER BY style_id`, c.Status, c.Query)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		items := []any{}
		total := 0
		for rows.Next() {
			var id, status, name string
			var rev, pub int64
			if e = rows.Scan(&id, &rev, &status, &name, &pub); e != nil {
				return nil, e
			}
			if total >= c.Offset && len(items) < c.Limit {
				items = append(items, map[string]any{"styleId": id, "name": name, "revision": rev, "status": status, "publishedRevision": pub})
			}
			total++
		}
		return map[string]any{"items": items, "total": total}, rows.Err()
	}
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	write := op != "get" && op != "readiness"
	raw, _ := json.Marshal(c)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if write {
		if _, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "style/"+actor+"/"+op+"/"+c.RequestID); e != nil {
			return nil, e
		}
		var old string
		var reply json.RawMessage
		e = tx.QueryRowContext(ctx, "SELECT digest,response FROM control_style_receipt WHERE actor=$1 AND operation=$2 AND request_id=$3", actor, op, c.RequestID).Scan(&old, &reply)
		if e == nil {
			if old != digest {
				return nil, conflictStyle("同一请求号的参数不一致")
			}
			return reply, nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return nil, e
		}
	}
	var rec styleRecord
	if op == "create" {
		rec = styleRecord{ID: c.ID, Revision: 1, Status: "draft", Draft: *c.Definition}
		b, _ := json.Marshal(rec.Draft)
		res, err := tx.ExecContext(ctx, "INSERT INTO control_style(style_id,revision,status,draft) VALUES($1,1,'draft',$2) ON CONFLICT DO NOTHING", c.ID, string(b))
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, conflictStyle("风格标识已存在")
		}
	} else {
		q := "SELECT style_id,revision,status,coalesce(published_revision,0),draft FROM control_style WHERE style_id=$1"
		if write {
			q += " FOR UPDATE"
		}
		var b []byte
		e = tx.QueryRowContext(ctx, q, c.ID).Scan(&rec.ID, &rec.Revision, &rec.Status, &rec.Published, &b)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, missingStyle()
		}
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &rec.Draft); e != nil {
			return nil, e
		}
		if op == "get" {
			return rec, nil
		}
		if op == "readiness" {
			issues, err := styleIssues(ctx, tx, rec.Draft, false)
			return map[string]any{"ready": len(issues) == 0, "issues": issues, "revision": rec.Revision}, err
		}
		if c.Revision != rec.Revision {
			return nil, conflictStyle("风格修订已变更")
		}
		rec.Revision++
		switch op {
		case "update":
			rec.Draft = *c.Definition
		case "withdraw":
			if rec.Status != "active" {
				return nil, conflictStyle("仅已发布风格可以撤回")
			}
			rec.Status = "withdrawn"
			rec.Published = 0
		case "publish":
			issues, err := styleIssues(ctx, tx, rec.Draft, true)
			if err != nil {
				return nil, err
			}
			if len(issues) > 0 {
				return nil, domain.NewError(422, "style_not_ready", strings.Join(issues, ", "))
			}
			rec.Published = rec.Revision
			rec.Status = "active"
			if _, e = tx.ExecContext(ctx, "INSERT INTO control_style_snapshot(style_id,revision,definition) SELECT style_id,$2,draft FROM control_style WHERE style_id=$1", c.ID, rec.Revision); e != nil {
				return nil, e
			}
		default:
			return nil, domain.NewError(400, "invalid_operation", "风格操作无效")
		}
		b, _ = json.Marshal(rec.Draft)
		if _, e = tx.ExecContext(ctx, "UPDATE control_style SET revision=$2,status=$3,published_revision=nullif($4::bigint,0),draft=$5 WHERE style_id=$1", c.ID, rec.Revision, rec.Status, rec.Published, string(b)); e != nil {
			return nil, e
		}
	}
	response := map[string]any{"styleId": c.ID, "revision": rec.Revision, "status": rec.Status, "publishedRevision": rec.Published}
	if rec.Published > 0 {
		response["publicationId"] = fmt.Sprintf("%s:%d", c.ID, rec.Published)
		response["path"] = "/prompts/styles/" + c.ID
	}
	b, _ := json.Marshal(response)
	if _, e = tx.ExecContext(ctx, "INSERT INTO control_style_receipt(actor,operation,request_id,style_id,digest,response,reason) VALUES($1,$2,$3,$4,$5,$6,$7)", actor, op, c.RequestID, c.ID, digest, string(b), c.Reason); e != nil {
		return nil, e
	}
	return response, tx.Commit()
}

func (p *Postgres) MemberStyles(ctx context.Context, org string, c domain.StyleCommand) (any, error) {
	tx, e := p.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `SELECT v.definition FROM control_style s JOIN control_style_snapshot v ON s.style_id=v.style_id AND s.published_revision=v.revision
 WHERE s.status='active' AND (s.style_id=$1 OR $1='') AND (v.definition->>'audience'='hub_members' OR $2=$3)
 ORDER BY s.style_id`, c.ID, org, domain.AssetOfficialOrganization)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var defs []domain.StyleDefinition
	for rows.Next() {
		var raw []byte
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		var d domain.StyleDefinition
		if json.Unmarshal(raw, &d) == nil && strings.Contains(strings.ToLower(d.Name+" "+strings.Join(d.Tags, " ")), strings.ToLower(c.Query)) {
			defs = append(defs, d)
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	items := []any{}
	total := 0
	for _, d := range defs {
		issues, err := styleIssues(ctx, tx, d, false)
		if err != nil {
			return nil, err
		}
		if len(issues) > 0 {
			continue
		}
		if c.ID != "" {
			return d, nil
		}
		if total >= c.Offset && len(items) < c.Limit {
			items = append(items, map[string]any{"styleId": d.ID, "name": d.Name, "tags": d.Tags, "cover": d.Cover, "summary": d.Summary})
		}
		total++
	}
	if c.ID != "" {
		return nil, missingStyle()
	}
	return map[string]any{"items": items, "total": total}, nil
}
