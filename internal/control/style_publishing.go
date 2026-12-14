package control

import (
	"context"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"strings"
)

func (s *Service) Styles(ctx context.Context, subject, op string, c domain.StyleCommand) (any, error) {
	repo, ok := s.repository.(store.StyleStore)
	if !ok {
		return nil, domain.NewError(503, "style_unavailable", "风格存储不可用")
	}
	if c.Limit == 0 {
		c.Limit = 50
	}
	if c.Limit < 1 || c.Limit > 100 || c.Offset < 0 {
		return nil, assetBad("分页参数无效")
	}
	if op == "member" {
		org, _, _, err := s.activeOrganization(ctx, subject)
		if err != nil {
			return nil, err
		}
		if org.Status == "冻结" {
			return nil, domain.NewError(403, "organization_frozen", "组织冻结")
		}
		return repo.MemberStyles(ctx, org.OrganizationID, c)
	}
	if _, err := s.requireAssetOperator(ctx, subject); err != nil {
		return nil, err
	}
	if op == "create" || op == "update" {
		if c.Definition == nil {
			return nil, assetBad("缺少 definition")
		}
		if op == "create" {
			c.ID = c.Definition.ID
		}
		if c.ID != c.Definition.ID {
			return nil, assetBad("禁止修改 styleId")
		}
	}
	if op != "list" && !domain.StyleKey.MatchString(c.ID) {
		return nil, assetBad("无效 styleId")
	}
	if op != "list" && op != "get" && op != "readiness" {
		if strings.TrimSpace(c.RequestID) == "" || len(c.RequestID) > 160 {
			return nil, assetBad("请求编号无效")
		}
		if op != "create" && c.Revision < 1 {
			return nil, assetBad("请指定修订")
		}
		if op == "withdraw" && strings.TrimSpace(c.Reason) == "" {
			return nil, assetBad("缺少撤回原因")
		}
	}
	return repo.StyleOperation(ctx, subject, op, c)
}
