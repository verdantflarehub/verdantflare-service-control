package store

import (
	"context"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// SetAssetOperator is available only to the controlled administrative command.
// A tenant member mutation never accepts this role.
func (p *Postgres) SetAssetOperator(ctx context.Context, subject, org string, grant bool) (roles []string, changed bool, err error) {
	if org != domain.AssetOfficialOrganization {
		return nil, false, domain.NewError(403, "asset_organization_forbidden", "只能管理 VF 官方组织的资产运营角色")
	}
	err = p.mutate(ctx, func(m *Memory) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		u, ok := m.users[subject]
		if !ok {
			return domain.NewError(404, "center_user_not_found", "主体不存在")
		}
		for i, membership := range u.Memberships {
			if membership.OrganizationID != org {
				continue
			}
			if membership.Status == "停用" {
				return domain.NewError(409, "membership_disabled", "成员已停用")
			}
			roles = []string{}
			found := false
			for _, r := range membership.Roles {
				if r == "asset_ops_admin" {
					found = true
					if !grant {
						continue
					}
				}
				roles = append(roles, r)
			}
			if grant && !found {
				roles = append(roles, "asset_ops_admin")
			}
			changed = found != grant
			u.Memberships[i].Roles = roles
			m.users[subject] = u
			return nil
		}
		return domain.NewError(404, "membership_not_found", "该主体不在官方组织")
	})
	return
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
