package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillversion"
)

type skillVersionQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type SkillVersionState struct {
	Mode           string `json:"versioningState"`
	WritesPaused   bool   `json:"writesPaused"`
	Sequence       int64  `json:"sequence"`
	BaselineSHA256 string `json:"baselineSha256"`
}

// No DDL is performed here. Missing tables/columns keep an enforcing replica
// unready; migration 022 is an explicit operator action.
func (p *Postgres) CheckSkillVersionStorage(ctx context.Context) error {
	for _, query := range []string{
		`SELECT singleton,mode,writes_paused,sequence,baseline_sha256 FROM control_skill_version_state LIMIT 0`,
		`SELECT version_key,skill_id,package_version,legacy_release_id,release_id,metadata FROM control_skill_version LIMIT 0`,
		`SELECT version_key,name,data FROM control_skill_version_file LIMIT 0`,
		`SELECT version_key,status,revision,published_at,withdrawn_at FROM control_skill_version_status LIMIT 0`,
		`SELECT skill_id,state FROM control_skill_version_pointer LIMIT 0`,
		`SELECT entry_id,roots FROM control_skill_bundle_baseline LIMIT 0`,
		`SELECT sequence,receipt,pointers FROM control_skill_version_snapshot LIMIT 0`,
		`SELECT task_id,sequence,receipt FROM control_skill_version_receipt LIMIT 0`,
		`SELECT action,actor_subject,organization_id,token_id,object_id,evidence FROM control_skill_version_audit LIMIT 0`,
	} {
		rows, err := p.db.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		if err = rows.Close(); err != nil {
			return err
		}
	}
	return nil
}

func versionDBKey(ref domain.SkillVersionRef) string {
	return skillversion.Digest([]string{ref.SkillID, ref.PackageVersion, ref.LegacyReleaseID})
}

func readSkillVersionState(ctx context.Context, q skillVersionQuery, lock bool) (SkillVersionState, error) {
	var state SkillVersionState
	query := `SELECT mode,writes_paused,sequence,baseline_sha256 FROM control_skill_version_state WHERE singleton=TRUE`
	if lock {
		query += ` FOR UPDATE`
	}
	err := q.QueryRowContext(ctx, query).Scan(&state.Mode, &state.WritesPaused, &state.Sequence, &state.BaselineSHA256)
	return state, err
}

func (p *Postgres) SkillVersionState(ctx context.Context) (SkillVersionState, error) {
	return readSkillVersionState(ctx, p.db, false)
}

// An uninstalled schema is legacy; an active database must not be silently
// downgraded by a replica with its feature flag disabled.
func (p *Postgres) OptionalSkillVersionState(ctx context.Context) (SkillVersionState, bool, error) {
	var name sql.NullString
	if err := p.db.QueryRowContext(ctx, `SELECT to_regclass('public.control_skill_version_state')::text`).Scan(&name); err != nil {
		return SkillVersionState{}, false, err
	}
	if !name.Valid {
		return SkillVersionState{Mode: "legacy"}, false, nil
	}
	state, err := readSkillVersionState(ctx, p.db, false)
	return state, true, err
}

func versionCatalog(ctx context.Context, q skillVersionQuery) skillversion.Catalog {
	return func(id string) (domain.SkillCatalogEntry, error) {
		entry, err := scanSkillEntry(q.QueryRowContext(ctx, `SELECT `+skillEntryColumns+` FROM control_skill_catalog_entry WHERE entry_id=$1 FOR SHARE`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return entry, domain.NewError(404, "skill_not_found", "技能条目不存在")
		}
		return entry, err
	}
}

func versionLookup(ctx context.Context, q skillVersionQuery) skillversion.Lookup {
	return func(ref domain.SkillVersionRef) (domain.SkillVersion, error) {
		var version domain.SkillVersion
		var raw []byte
		err := q.QueryRowContext(ctx, `SELECT v.metadata,s.status,s.revision,s.published_at,s.withdrawn_at FROM control_skill_version v JOIN control_skill_version_status s USING(version_key) WHERE v.version_key=$1`, versionDBKey(ref)).Scan(&raw, &version.Status, &version.StatusRevision, &version.PublishedAt, &version.WithdrawnAt)
		if errors.Is(err, sql.ErrNoRows) {
			return version, skillversion.Missing()
		}
		if err != nil {
			return version, err
		}
		status, revision, published, withdrawn := version.Status, version.StatusRevision, version.PublishedAt, version.WithdrawnAt
		if err = json.Unmarshal(raw, &version); err != nil {
			return version, err
		}
		version.Status, version.StatusRevision, version.PublishedAt, version.WithdrawnAt = status, revision, published, withdrawn
		if version.Ref.LegacyReleaseID != "" {
			// Old download/withdrawal remains the authority for historical bytes.
			err = q.QueryRowContext(ctx, `SELECT status,published_at,withdrawn_at FROM control_skill_release WHERE release_id=$1`, version.Ref.LegacyReleaseID).Scan(&version.Status, &version.PublishedAt, &version.WithdrawnAt)
			if err != nil {
				return version, err
			}
		}
		return version, nil
	}
}

func readVersionPointer(ctx context.Context, q skillVersionQuery, id string) (domain.SkillVersionPointer, error) {
	ptr := domain.SkillVersionPointer{SkillID: id}
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT state FROM control_skill_version_pointer WHERE skill_id=$1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ptr, nil
	}
	if err != nil {
		return ptr, err
	}
	err = json.Unmarshal(raw, &ptr)
	return ptr, err
}

func insertSkillVersion(ctx context.Context, tx *sql.Tx, version domain.SkillVersion) error {
	key := versionDBKey(version.Ref)
	metadata := version
	metadata.Status, metadata.StatusRevision, metadata.PublishedAt, metadata.WithdrawnAt = "", 0, nil, nil
	raw, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version(version_key,skill_id,package_version,legacy_release_id,release_id,metadata) VALUES($1,$2,$3,$4,$5,$6)`, key, version.Ref.SkillID, version.Ref.PackageVersion, version.Ref.LegacyReleaseID, version.ReleaseID, raw); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_status(version_key,status,revision,published_at,withdrawn_at) VALUES($1,$2,$3,$4,$5)`, key, version.Status, version.StatusRevision, version.PublishedAt, version.WithdrawnAt); err != nil {
		return err
	}
	for _, file := range version.Files {
		if len(file.Data) == 0 {
			continue
		} // historical file bytes stay in old tables
		if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_file(version_key,name,data) VALUES($1,$2,$3)`, key, file.Name, file.Data); err != nil {
			return err
		}
	}
	return nil
}

func versionAudit(ctx context.Context, tx *sql.Tx, actor domain.CatalogUpdateActor, action, id string, evidence any) error {
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_audit(action,actor_subject,organization_id,token_id,object_id,evidence) VALUES($1,$2,$3,$4,$5,$6)`, action, actor.Subject, actor.OrganizationID, actor.TokenID, id, raw)
	return err
}

func beginSkillVersionTx(ctx context.Context, db *sql.DB, actor domain.CatalogUpdateActor) (*sql.Tx, SkillVersionState, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, SkillVersionState{}, err
	}
	fail := func(err error) (*sql.Tx, SkillVersionState, error) {
		tx.Rollback()
		return nil, SkillVersionState{}, err
	}
	// Bound all waits, including the account row; never return nonblocking busy.
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='8s'`); err != nil {
		return fail(err)
	}
	if _, err = catalogUpdateAccount(ctx, tx, actor, true); err != nil {
		return fail(err)
	}
	state, err := readSkillVersionState(ctx, tx, true)
	if err != nil {
		return fail(err)
	}
	return tx, state, nil
}

func (p *Postgres) RegisterSkillVersion(ctx context.Context, actor domain.CatalogUpdateActor, version domain.SkillVersion) (domain.SkillVersion, bool, error) {
	tx, state, err := beginSkillVersionTx(ctx, p.db, actor)
	if err != nil {
		return version, false, err
	}
	defer tx.Rollback()
	if state.WritesPaused || state.Mode == "legacy" {
		return version, false, domain.NewError(409, "skill_version_not_enabled", "独立技能写入尚未准备或已暂停")
	}
	version, err = skillversion.Register(version, versionCatalog(ctx, tx), versionLookup(ctx, tx))
	if err != nil {
		return version, false, err
	}
	existing, err := versionLookup(ctx, tx)(version.Ref)
	if err == nil {
		if existing.ContentSHA256 != version.ContentSHA256 {
			return version, false, skillversion.Conflict()
		}
		return existing, false, nil
	}
	if failure, ok := err.(*domain.Error); !ok || failure.Status != 404 {
		return version, false, err
	}
	version.Status, version.StatusRevision, version.CreatedAt, version.CreatedBy = "candidate", 1, time.Now().UTC(), actor.Subject
	if err = insertSkillVersion(ctx, tx, version); err != nil {
		return version, false, err
	}
	if err = versionAudit(ctx, tx, actor, "register", version.Ref.SkillID, map[string]string{"contentSha256": version.ContentSHA256, "releaseId": version.ReleaseID}); err != nil {
		return version, false, err
	}
	for i := range version.Files {
		version.Files[i].Data = nil
	}
	return version, true, tx.Commit()
}

func (p *Postgres) SkillVersionByRelease(ctx context.Context, releaseID string) (domain.SkillVersion, error) {
	return skillVersionByRelease(ctx, p.db, releaseID)
}

func skillVersionByRelease(ctx context.Context, q skillVersionQuery, releaseID string) (domain.SkillVersion, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT metadata FROM control_skill_version WHERE release_id=$1 AND package_version<>''`, releaseID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SkillVersion{}, skillversion.Missing()
	}
	if err != nil {
		return domain.SkillVersion{}, err
	}
	var version domain.SkillVersion
	if err = json.Unmarshal(raw, &version); err != nil {
		return version, err
	}
	return versionLookup(ctx, q)(version.Ref)
}

func (p *Postgres) SkillVersionReady(ctx context.Context, actor domain.CatalogUpdateActor, releaseID string) (domain.SkillVersion, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SkillVersion{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='8s'`); err != nil {
		return domain.SkillVersion{}, err
	}
	if _, err = catalogUpdateAccount(ctx, tx, actor, false); err != nil {
		return domain.SkillVersion{}, err
	}
	var state SkillVersionState
	err = tx.QueryRowContext(ctx, `SELECT mode,writes_paused,sequence,baseline_sha256 FROM control_skill_version_state WHERE singleton=TRUE FOR SHARE`).Scan(&state.Mode, &state.WritesPaused, &state.Sequence, &state.BaselineSHA256)
	if err != nil {
		return domain.SkillVersion{}, err
	}
	version, err := skillVersionByRelease(ctx, tx, releaseID)
	if err != nil {
		return version, err
	}
	if state.Mode != "active" || state.WritesPaused {
		return version, domain.NewError(409, "skill_version_not_enabled", "独立版本写入尚未激活或已暂停")
	}
	_, err = skillversion.Available(version, versionCatalog(ctx, tx), versionLookup(ctx, tx), true)
	return version, err
}

func (p *Postgres) SkillVersionPointers(ctx context.Context) ([]domain.SkillVersionPointer, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT p.state FROM control_skill_version_pointer p JOIN control_skill_catalog_entry c ON c.entry_id=p.skill_id WHERE c.visibility='listed' AND c.kind='skill' ORDER BY c.entry_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.SkillVersionPointer{}
	for rows.Next() {
		var raw []byte
		var pointer domain.SkillVersionPointer
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &pointer); err != nil {
			return nil, err
		}
		result = append(result, pointer)
	}
	return result, rows.Err()
}

func (p *Postgres) SkillVersionList(ctx context.Context, id string, candidates bool) (domain.SkillVersionList, error) {
	// A consistent read protects plans/list from mixing a pointer and its state.
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	defer tx.Rollback()
	state, err := readSkillVersionState(ctx, tx, false)
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	ptr, err := readVersionPointer(ctx, tx, id)
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT metadata FROM control_skill_version WHERE skill_id=$1 ORDER BY metadata->>'createdAt' DESC,version_key`, id)
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	refs := []domain.SkillVersionRef{}
	for rows.Next() {
		var raw []byte
		var version domain.SkillVersion
		if err = rows.Scan(&raw); err != nil {
			break
		}
		if err = json.Unmarshal(raw, &version); err != nil {
			break
		}
		refs = append(refs, version.Ref)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	result := domain.SkillVersionList{VersioningState: state.Mode, Pointer: ptr, Items: []domain.SkillVersion{}}
	for _, ref := range refs {
		version, err := versionLookup(ctx, tx)(ref)
		if err != nil {
			return result, err
		}
		if candidates || version.Status != "candidate" {
			result.Items = append(result.Items, version)
		}
	}
	return result, nil
}

// RunSkillVersionAction deliberately does NOT invoke the cross-connection
// RunCatalogAction callback. Each phase uses one connection; the apply phase
// commits business effects, immutable receipt, snapshot and stage atomically.
func (p *Postgres) RunSkillVersionAction(ctx context.Context, actor domain.CatalogUpdateActor, id string) (domain.CatalogUpdate, error) {
	tx, state, err := beginSkillVersionTx(ctx, p.db, actor)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	defer tx.Rollback()
	task, err := scanCatalogUpdate(tx.QueryRowContext(ctx, `SELECT state FROM control_catalog_update WHERE task_id=$1 AND organization_id=$2 AND subject=$3 AND kind='skill' AND environment=$4 FOR UPDATE`, id, actor.OrganizationID, actor.Subject, actor.Environment))
	if err != nil {
		return task, err
	}
	if task.Operation == "skill.withdraw" {
		return p.runLegacySkillWithdraw(ctx, tx, state, actor, task)
	}
	if task.Stage == domain.CatalogUpdateAborted {
		return task, domain.NewError(409, "update_task_aborted", "原技能任务已由运维作废，不可恢复写入；重新回读后使用新请求")
	}
	var input domain.SkillVersionOperation
	if err = skillrelease.StrictJSON(task.Candidate, &input); err != nil {
		return task, domain.NewError(400, "update_candidate_invalid", "版本候选含未知或重复字段")
	}
	if err = skillversion.ValidateOperation(task.Operation, input); err != nil {
		return task, err
	}
	if task.Stage == domain.CatalogUpdateVerified {
		return task, nil
	}
	get, catalog := versionLookup(ctx, tx), versionCatalog(ctx, tx)
	step := func(stage domain.CatalogUpdateStage) {
		task.Stage = stage
		task.Steps = append(task.Steps, domain.CatalogUpdateStep{Stage: stage, At: time.Now().UTC()})
	}
	if task.Stage != domain.CatalogUpdateBaseline {
		digest, err := skillversion.TaskDigest(task)
		if err != nil || digest != task.CandidateSHA256 {
			return task, domain.NewError(409, "update_candidate_changed", "版本任务基线或候选发生变化")
		}
	}
	switch task.Stage {
	case domain.CatalogUpdateBaseline:
		if state.Mode != "active" || state.WritesPaused {
			return task, domain.NewError(409, "skill_version_not_enabled", "独立技能发布未激活或已暂停")
		}
		pointer, err := readVersionPointer(ctx, tx, task.ObjectID)
		if err != nil {
			return task, err
		}
		proposal, err := skillversion.Apply(task, input, pointer, catalog, get, state.Sequence+1, time.Now().UTC())
		if err != nil {
			return task, err
		}
		task.Baseline, err = json.Marshal(map[string]any{"pointer": pointer, "target": proposal.Version.Ref, "closureSha256": proposal.Version.ClosureSHA256})
		if err != nil {
			return task, err
		}
		task.CandidateSHA256, err = skillversion.TaskDigest(task)
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateCandidate)
		step(domain.CatalogUpdateReady)
	case domain.CatalogUpdateReady:
		// A committed receipt wins over pointer CAS, even if another operation
		// has legitimately moved the pointer since this task applied.
		receipt, found, err := readVersionReceipt(ctx, tx, task.ID)
		if err != nil {
			return task, err
		}
		if !found {
			if state.Mode != "active" || state.WritesPaused {
				return task, domain.NewError(409, "skill_version_not_enabled", "技能写入已暂停")
			}
			pointer, err := readVersionPointer(ctx, tx, task.ObjectID)
			if err != nil {
				return task, err
			}
			change, err := skillversion.Apply(task, input, pointer, catalog, get, state.Sequence+1, time.Now().UTC())
			if err != nil {
				return task, err
			}
			if err = commitVersionChange(ctx, tx, actor, change); err != nil {
				return task, err
			}
			receipt = change.Receipt
		} else if err = verifyStoredReceipt(ctx, tx, task, receipt); err != nil {
			return task, err
		}
		task.Receipt, err = json.Marshal(receipt)
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateApplied)
	case domain.CatalogUpdateApplied:
		receipt, found, err := readVersionReceipt(ctx, tx, task.ID)
		if err != nil {
			return task, err
		}
		if !found {
			return task, domain.NewError(409, "skill_receipt_invalid", "已执行任务缺少不可变回执")
		}
		if err = verifyStoredReceipt(ctx, tx, task, receipt); err != nil {
			return task, err
		}
		task.Result, err = json.Marshal(map[string]any{"receipt": receipt, "verifiedAgainst": "immutable_snapshot", "isCurrentClaim": false})
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateVerified)
	default:
		return task, domain.NewError(409, "update_stage_invalid", "技能版本任务阶段无效")
	}
	task.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(task)
	if err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, task.ID, raw); err != nil {
		return task, err
	}
	return task, tx.Commit()
}

func readVersionReceipt(ctx context.Context, q skillVersionQuery, id string) (domain.SkillVersionReceipt, bool, error) {
	var receipt domain.SkillVersionReceipt
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT receipt FROM control_skill_version_receipt WHERE task_id=$1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, false, nil
	}
	if err != nil {
		return receipt, false, err
	}
	err = json.Unmarshal(raw, &receipt)
	return receipt, err == nil, err
}

func verifyStoredReceipt(ctx context.Context, q skillVersionQuery, task domain.CatalogUpdate, receipt domain.SkillVersionReceipt) error {
	var raw []byte
	var snapshot domain.SkillVersionReceipt
	if err := q.QueryRowContext(ctx, `SELECT receipt FROM control_skill_version_snapshot WHERE sequence=$1`, receipt.Sequence).Scan(&raw); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	return skillversion.VerifyReceipt(task, receipt, snapshot)
}

func commitVersionChange(ctx context.Context, tx *sql.Tx, actor domain.CatalogUpdateActor, change skillversion.Change) error {
	version := change.Version
	if version.Ref.PackageVersion != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE control_skill_version_status SET status=$2,revision=$3,published_at=$4,withdrawn_at=$5 WHERE version_key=$1`, versionDBKey(version.Ref), version.Status, version.StatusRevision, version.PublishedAt, version.WithdrawnAt); err != nil {
			return err
		}
	}
	ptr, err := json.Marshal(change.Pointer)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_pointer(skill_id,state) VALUES($1,$2) ON CONFLICT(skill_id) DO UPDATE SET state=EXCLUDED.state`, change.Pointer.SkillID, ptr); err != nil {
		return err
	}
	return commitSkillVersionEvidence(ctx, tx, actor, change.Receipt)
}

func commitSkillVersionEvidence(ctx context.Context, tx *sql.Tx, actor domain.CatalogUpdateActor, receipt domain.SkillVersionReceipt) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE control_skill_version_state SET sequence=$1 WHERE singleton=TRUE`, receipt.Sequence); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_snapshot(sequence,receipt,pointers) SELECT $1,$2,COALESCE(jsonb_object_agg(skill_id,state),'{}'::jsonb) FROM control_skill_version_pointer`, receipt.Sequence, raw); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_receipt(task_id,sequence,receipt) VALUES($1,$2,$3)`, receipt.TaskID, receipt.Sequence, raw); err != nil {
		return err
	}
	return versionAudit(ctx, tx, actor, receipt.Operation, receipt.SkillID, receipt)
}

// Referenced by migration checks and member readers; no latest/version sorting.
func legacySkillVersion(release domain.SkillRelease, id string) (domain.SkillVersion, error) {
	version := domain.SkillVersion{ReleaseID: release.ReleaseID, ArchiveSHA256: release.ArchiveSHA256, ManifestSHA256: release.ManifestSHA256, Source: release.Source,
		Status: release.Status, StatusRevision: 1, CreatedAt: release.CreatedAt, CreatedBy: release.CreatedBy, PublishedAt: release.PublishedAt, WithdrawnAt: release.WithdrawnAt, Files: []domain.SkillReleaseFile{}, Dependencies: []domain.SkillVersionRef{}}
	var target *domain.SkillReleaseFile
	for i := range release.Files {
		f := &release.Files[i]
		if f.Kind == "package" && f.SkillID == id {
			target = f
			break
		}
	}
	if target == nil {
		return version, skillversion.Missing()
	}
	version.Ref = domain.SkillVersionRef{SkillID: id, LegacyReleaseID: release.ReleaseID, SHA256: target.SHA256}
	for _, f := range release.Files {
		if f.Kind != "package" || f.SkillID == id {
			f.Data = nil
			version.Files = append(version.Files, f)
		}
	}
	for _, required := range target.Requires {
		found := false
		for _, f := range release.Files {
			if f.Kind == "package" && f.SkillID == required {
				version.Dependencies = append(version.Dependencies, domain.SkillVersionRef{SkillID: required, LegacyReleaseID: release.ReleaseID, SHA256: f.SHA256})
				found = true
				break
			}
		}
		if !found {
			return version, domain.NewError(422, "skill_dependency_invalid", "历史批次缺少其声明的固定依赖")
		}
	}
	slices.SortFunc(version.Dependencies, func(a, b domain.SkillVersionRef) int {
		if a.SkillID < b.SkillID {
			return -1
		}
		if a.SkillID > b.SkillID {
			return 1
		}
		return 0
	})
	return version, nil
}
