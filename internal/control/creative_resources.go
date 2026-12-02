package control

import (
	"context"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (s *Service) ListCreativeResources(ctx context.Context, subject, mediaType, postKind string) ([]domain.CreativeResource, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return nil, err
	}
	return s.repository.ListCreativeResources(ctx, org.OrganizationID, mediaType, postKind)
}

func (s *Service) GetCreativeResource(ctx context.Context, subject, resourceID string) (domain.CreativeResource, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResource{}, err
	}
	return s.repository.GetCreativeResource(ctx, org.OrganizationID, resourceID)
}

func (s *Service) GetPublicKnowledgeOG(ctx context.Context, resourceID string) (domain.CreativeResource, domain.CreativeResourceImage, error) {
	return s.repository.GetPublicKnowledgeOG(ctx, resourceID)
}

func (s *Service) GetCreativeResourceImage(ctx context.Context, subject, resourceID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceImage(ctx, org.OrganizationID, resourceID)
}

func (s *Service) GetCreativeResourceImageMeta(ctx context.Context, subject, resourceID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceImageMeta(ctx, org.OrganizationID, resourceID)
}

func (s *Service) GetCreativeResourceVideo(ctx context.Context, subject, resourceID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceVideo(ctx, org.OrganizationID, resourceID)
}

func (s *Service) GetCreativeResourceVideoMeta(ctx context.Context, subject, resourceID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceVideoMeta(ctx, org.OrganizationID, resourceID)
}

func (s *Service) GetCreativeResourceItemImage(ctx context.Context, subject, resourceID, itemID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceItemImage(ctx, org.OrganizationID, resourceID, itemID)
}

func (s *Service) GetCreativeResourceItemImageMeta(ctx context.Context, subject, resourceID, itemID string) (domain.CreativeResourceImage, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResourceImage{}, err
	}
	return s.repository.GetCreativeResourceItemImageMeta(ctx, org.OrganizationID, resourceID, itemID)
}

func (s *Service) SetCreativeResourceCover(ctx context.Context, subject, resourceID, itemID string) (domain.CreativeResource, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResource{}, err
	}
	if err := s.requireCreativeOwner(ctx, org.OrganizationID, resourceID); err != nil {
		return domain.CreativeResource{}, err
	}
	return s.repository.SetCreativeResourceCover(ctx, org.OrganizationID, resourceID, itemID)
}

func (s *Service) UpdateCreativeResource(ctx context.Context, subject, resourceID, title, prompt, subjectCategory string) (domain.CreativeResource, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResource{}, err
	}
	if err := s.requireCreativeOwner(ctx, org.OrganizationID, resourceID); err != nil {
		return domain.CreativeResource{}, err
	}
	return s.repository.UpdateCreativeResource(ctx, org.OrganizationID, resourceID, title, prompt, subjectCategory)
}

func (s *Service) DeleteCreativeResourceItem(ctx context.Context, subject, resourceID, itemID string) (domain.CreativeResource, bool, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResource{}, false, err
	}
	if err := s.requireCreativeOwner(ctx, org.OrganizationID, resourceID); err != nil {
		return domain.CreativeResource{}, false, err
	}
	return s.repository.DeleteCreativeResourceItem(ctx, org.OrganizationID, resourceID, itemID)
}

func (s *Service) WithdrawCreativeResource(ctx context.Context, subject, resourceID string) (domain.CreativeResource, error) {
	org, _, _, err := s.repository.ActiveOrganization(ctx, subject)
	if err != nil {
		return domain.CreativeResource{}, err
	}
	if err := s.requireCreativeOwner(ctx, org.OrganizationID, resourceID); err != nil {
		return domain.CreativeResource{}, err
	}
	return s.repository.WithdrawCreativeResource(ctx, org.OrganizationID, resourceID)
}

func (s *Service) requireCreativeOwner(ctx context.Context, orgID, id string) error {
	r, err := s.repository.GetCreativeResource(ctx, orgID, id)
	if err != nil {
		return err
	}
	if r.OrganizationID != orgID || r.OrganizationID == domain.AssetOfficialOrganization || r.OrganizationID == "verdantflare-team" {
		return domain.NewError(403, "resource_write_forbidden", "官方作品请通过资产发布管理，不可从客户页面修改")
	}
	return nil
}
