package store

import (
	"context"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// SetAssetOperator is available only to the controlled administrative command.
// A tenant member mutation never accepts this role.
func (p *Postgres) SetAssetOperator(ctx context.Context, subject, org string, grant bool) (roles []string, changed bool, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var writeErr error
		roles, changed, writeErr = m.SetAssetOperator(subject, org, grant)
		return writeErr
	})
	return
}

func (m *Memory) SetAssetOperator(subject, org string, grant bool) (roles []string, changed bool, err error) {
	if org != domain.AssetOfficialOrganization {
		return nil, false, domain.NewError(403, "asset_organization_forbidden", "只能管理 VF 官方组织的资产运营角色")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[subject]
	if !ok {
		return nil, false, domain.NewError(404, "center_user_not_found", "主体不存在")
	}
	if grant && u.CenterUserID == "" {
		return nil, false, domain.NewError(409, "center_user_unbound", "主体尚未绑定 Center User")
	}
	canonical, valid := normalizedMemberships(u)
	if !valid {
		return nil, false, domain.NewError(409, "asset_operator_alias_conflict", "登录别名的成员事实存在冲突")
	}
	canonicalJSON, _ := json.Marshal(canonical)
	for key, alias := range m.users {
		if key != subject && (u.CenterUserID == "" || alias.CenterUserID != u.CenterUserID) {
			continue
		}
		members, valid := normalizedMemberships(alias)
		raw, _ := json.Marshal(members)
		if !valid || string(raw) != string(canonicalJSON) {
			return nil, false, domain.NewError(409, "asset_operator_alias_conflict", "登录别名的成员事实存在冲突，请先核对绑定")
		}
	}
	for _, membership := range u.Memberships {
		if membership.OrganizationID != org {
			continue
		}
		if grant && membership.Status != "正常" {
			return nil, false, domain.NewError(409, "membership_disabled", "仅可为正常状态成员授予资产运营角色")
		}
		roles = []string{}
		found := false
		for _, r := range membership.Roles {
			if domain.PublishingRole(r) == "asset_publish" {
				found = true
				if !grant {
					continue
				}
			}
			roles = append(roles, r)
		}
		if grant && !found {
			roles = append(roles, "asset_publish")
		}
		changed = found != grant
		for key, alias := range m.users {
			if key != subject && (u.CenterUserID == "" || alias.CenterUserID != u.CenterUserID) {
				continue
			}
			alias.Memberships = append([]domain.Membership(nil), alias.Memberships...)
			for i, membership := range alias.Memberships {
				if membership.OrganizationID == org {
					alias.Memberships[i].Roles = append([]string(nil), roles...)
				}
			}
			m.users[key] = alias
		}
		return roles, changed, nil
	}
	return nil, false, domain.NewError(404, "membership_not_found", "该主体不在官方组织")
}
func (p *Postgres) AssetOperatorRoles(ctx context.Context, subject, org string) ([]string, error) {
	return p.SkillOperatorRoles(ctx, subject, org)
}
func (p *Postgres) SweepAssetUploads(ctx context.Context) error {
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(720261202)`); e != nil {
		return e
	}
	if e = cleanAssetUploads(ctx, tx); e != nil {
		return e
	}
	return tx.Commit()
}
