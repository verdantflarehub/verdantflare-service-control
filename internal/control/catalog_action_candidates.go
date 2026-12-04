package control

import (
	"encoding/json"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/gateway"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillversion"
)

type catalogSkillReleaseCandidate = domain.LegacySkillReleaseOperation

type catalogAppEditorialCandidate struct {
	Revision int             `json:"expectedRevision"`
	Patch    PatchAppV2Input `json:"patch"`
}

type catalogSkillEditorialCandidate struct {
	Revision int                  `json:"expectedRevision"`
	Patch    PatchSkillEntryInput `json:"patch"`
}

type catalogModelEditorialCandidate struct {
	Revision *int               `json:"expectedRevision"`
	Model    domain.PublicModel `json:"model"`
}

type catalogAppVersionCandidate struct {
	Revision       int    `json:"expectedRevision"`
	Version        string `json:"version"`
	ManifestDigest string `json:"manifestDigest,omitempty"`
	PackageDigest  string `json:"packageDigest,omitempty"`
}

type catalogAppRegisterCandidate struct {
	Revision int                      `json:"expectedRevision"`
	Version  CreateOCIAppVersionInput `json:"version"`
}

type catalogAppLegacyEditorialCandidate struct {
	Revision int             `json:"expectedRevision"`
	Patch    ManagedAppInput `json:"patch"`
}
type catalogAppLegacyCandidate struct {
	Revision int                   `json:"expectedRevision"`
	Version  CreateAppVersionInput `json:"version"`
}
type catalogAppStationCandidate struct {
	Revision      int                         `json:"expectedRevision"`
	GrantRevision int                         `json:"expectedGrantRevision"`
	Version       string                      `json:"version"`
	Grant         CreateStationTestGrantInput `json:"grant"`
}

type catalogAppEntitlementCandidate struct {
	Revision            int    `json:"expectedRevision"`
	OrganizationID      string `json:"organizationId"`
	EntitlementRevision int    `json:"expectedEntitlementVersion"`
	Grant               *bool  `json:"grant"`
}

type catalogAppEnabledCandidate struct {
	Revision int    `json:"expectedRevision"`
	Enabled  *bool  `json:"enabled"`
	Reason   string `json:"reason,omitempty"`
}

type catalogModelUnpublishCandidate struct {
	Revision *int `json:"expectedRevision"`
}

func catalogActionCandidate(operation string, raw json.RawMessage) (any, error) {
	switch operation {
	case "skill.version.publish", "skill.version.rollback", "skill.version.withdraw":
		var candidate domain.SkillVersionOperation
		if err := skillrelease.StrictJSON(raw, &candidate); err != nil {
			return nil, domain.NewError(400, "update_candidate_invalid", "独立版本候选包含未知或重复字段")
		}
		if err := skillversion.ValidateOperation(operation, candidate); err != nil {
			return nil, err
		}
		return candidate, nil
	case "skill.publish", "skill.withdraw":
		return decodeCatalogCandidate[catalogSkillReleaseCandidate](raw)
	case "skill.editorial":
		return decodeCatalogCandidate[catalogSkillEditorialCandidate](raw)
	case "app.editorial":
		return decodeCatalogCandidate[catalogAppEditorialCandidate](raw)
	case "app.legacy_editorial":
		return decodeCatalogCandidate[catalogAppLegacyEditorialCandidate](raw)
	case "app.candidate":
		return decodeCatalogCandidate[catalogAppLegacyCandidate](raw)
	case "app.station_grant", "app.station_revoke":
		return decodeCatalogCandidate[catalogAppStationCandidate](raw)
	case "app.register":
		return decodeCatalogCandidate[catalogAppRegisterCandidate](raw)
	case "app.release":
		return decodeCatalogCandidate[catalogAppVersionCandidate](raw)
	case "app.entitlement":
		return decodeCatalogCandidate[catalogAppEntitlementCandidate](raw)
	case "app.enabled":
		return decodeCatalogCandidate[catalogAppEnabledCandidate](raw)
	case "model.editorial":
		return decodeCatalogCandidate[catalogModelEditorialCandidate](raw)
	case "model.unpublish":
		return decodeCatalogCandidate[catalogModelUnpublishCandidate](raw)
	case "model.billing":
		return decodeCatalogCandidate[gateway.ModelOpsBillingInput](raw)
	case "model.channel":
		return decodeCatalogCandidate[gateway.ModelOpsChannelUpdateInput](raw)
	case "model.disable":
		return decodeCatalogCandidate[gateway.ModelOpsChannelDisableInput](raw)
	case "model.alias":
		return decodeCatalogCandidate[gateway.ModelOpsAliasInput](raw)
	case "model.metadata":
		return decodeCatalogCandidate[gateway.ModelOpsMetadataInput](raw)
	case "model.publish":
		return decodeCatalogCandidate[PublishModelInput](raw)
	case "model.group":
		return decodeCatalogCandidate[gateway.ModelOpsGroupApplyInput](raw)
	case "model.legacy_prepare":
		return decodeCatalogCandidate[gateway.ModelOpsLegacyPrepareInput](raw)
	case "model.legacy_abort", "model.legacy_rollback":
		return decodeCatalogCandidate[gateway.ModelOpsLegacyRecoveryInput](raw)
	case "model.probe":
		return decodeCatalogCandidate[gateway.ModelOpsProbeInput](raw)
	default:
		return nil, domain.NewError(400, "update_operation_invalid", "不支持此专员操作")
	}
}
