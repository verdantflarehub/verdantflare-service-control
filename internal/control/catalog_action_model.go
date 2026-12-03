package control

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/gateway"
)

func (s *Service) runCatalogModel(ctx context.Context, subject string, task *domain.CatalogUpdate, candidate any) (any, error) {
	id := task.ObjectID
	switch in := candidate.(type) {
	case catalogModelEditorialCandidate:
		current, err := s.catalogModel(ctx, id)
		if err != nil {
			return nil, err
		}
		if in.Revision == nil || (in.Model.ID != "" && in.Model.ID != id) {
			return nil, catalogStateMismatch()
		}
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			if in.Model.PublicVisible != current.PublicVisible {
				return nil, domain.NewError(422, "update_operation_invalid", "公开状态须走发布或撤回操作")
			}
			return current, catalogRevisionMatches(*in.Revision, current.Revision, task.Stage, false)
		case domain.CatalogUpdateReady:
			return s.updateManagedModel(ctx, subject, id, in.Model, in.Revision)
		default:
			var receipt domain.PublicModel
			if json.Unmarshal(task.Receipt, &receipt) != nil || current.Revision != *in.Revision+1 || !sameCatalogReadback(current, receipt) {
				return nil, catalogStateMismatch()
			}
			return current, nil
		}
	case catalogModelUnpublishCandidate:
		current, err := s.catalogModel(ctx, id)
		if err != nil {
			return nil, err
		}
		desired := !current.PublicVisible && current.ExperienceMode == ""
		if in.Revision == nil {
			return nil, catalogStateMismatch()
		}
		if err := catalogRevisionMatches(*in.Revision, current.Revision, task.Stage, desired); err != nil {
			return nil, err
		}
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			if desired {
				return nil, domain.NewError(422, "update_no_change", "模型已经撤出目录与体验")
			}
			return current, nil
		case domain.CatalogUpdateReady:
			if desired {
				return current, nil
			}
			return s.UnpublishModel(ctx, subject, id, *in.Revision)
		default:
			if !desired || current.Revision != *in.Revision+1 {
				return nil, catalogStateMismatch()
			}
			return current, nil
		}
	case PublishModelInput:
		if in.ModelID != "" && in.ModelID != id {
			return nil, catalogStateMismatch()
		}
		in.ModelID, in.RequestID = id, task.ID
		return s.runCatalogModelPublication(ctx, subject, task, in)
	case gateway.ModelOpsGroupApplyInput:
		in.RequestID = task.ID
		if id != in.Group {
			return nil, catalogStateMismatch()
		}
		if task.Stage == domain.CatalogUpdateReady {
			return s.GatewayGroupApply(ctx, subject, in)
		}
		view, err := s.GatewayGroupPreview(ctx, subject)
		if err != nil {
			return nil, err
		}
		if task.Stage == domain.CatalogUpdateBaseline {
			if view.Group != in.Group || view.ExpectedGroupRevision != in.ExpectedGroupRevision {
				return nil, catalogStateMismatch()
			}
		} else {
			var receipt gateway.ModelOpsGroupResult
			if json.Unmarshal(task.Receipt, &receipt) != nil || !view.Exists || view.Group != receipt.Group || view.Ratio != receipt.Ratio || view.ExpectedGroupRevision != receipt.Revision {
				return nil, catalogStateMismatch()
			}
		}
		return view, nil
	case gateway.ModelOpsProbeInput:
		if in.ModelID != "" && in.ModelID != id {
			return nil, catalogStateMismatch()
		}
		in.ModelID, in.RequestID = id, task.ID
		switch task.Stage {
		case domain.CatalogUpdateReady:
			return s.GatewayModelProbe(ctx, subject, in)
		case domain.CatalogUpdateApplied:
			state, err := s.GatewayModelProbeStatus(ctx, subject, id, task.ID, in.ExpectedGatewayRevision)
			if err != nil {
				return nil, err
			}
			if state.VerifiedAt.IsZero() || state.BilledUSD > in.MaxUSD {
				return nil, catalogStateMismatch()
			}
			return state, nil
		default:
			snapshot, err := s.GatewayModelSnapshot(ctx, subject, id)
			if err != nil {
				return nil, err
			}
			if snapshot.Revision != in.ExpectedGatewayRevision || in.MaxUSD <= 0 {
				return nil, catalogStateMismatch()
			}
			return map[string]any{"gatewayRevision": snapshot.Revision, "maxUsd": in.MaxUSD}, nil
		}
	default:
		return s.runCatalogGatewayUpdate(ctx, subject, task, candidate)
	}
}

func (s *Service) catalogModel(ctx context.Context, id string) (domain.PublicModel, error) {
	models, err := s.repository.ListManagedModels(ctx)
	if err != nil {
		return domain.PublicModel{}, err
	}
	for _, model := range models {
		if model.ID == id {
			return model, nil
		}
	}
	return domain.PublicModel{}, domain.NewError(404, "MODEL_NOT_FOUND", "模型目录记录不存在")
}

func (s *Service) runCatalogModelPublication(ctx context.Context, subject string, task *domain.CatalogUpdate, input PublishModelInput) (any, error) {
	switch task.Stage {
	case domain.CatalogUpdateBaseline:
		model, err := s.catalogModel(ctx, input.ModelID)
		if err != nil {
			return nil, err
		}
		snapshot, err := s.GatewayModelSnapshot(ctx, subject, input.ModelID)
		if err != nil {
			return nil, err
		}
		if model.Revision != input.ExpectedCatalogRevision || snapshot.Revision != input.ExpectedGatewayRevision {
			return nil, catalogStateMismatch()
		}
		return map[string]any{"catalogRevision": model.Revision, "gatewayRevision": snapshot.Revision}, nil
	case domain.CatalogUpdateReady:
		previous, err := s.ModelPublicationStatus(ctx, subject, input.ModelID)
		if err == nil && previous.RequestID == task.ID {
			return s.ResumeModelPublication(ctx, subject, input.ModelID, task.ID)
		}
		var failure *domain.Error
		if err != nil && (!errors.As(err, &failure) || failure.Status != 404) {
			return nil, err
		}
		return s.PublishModel(ctx, subject, input)
	default:
		var receipt ModelPublicationResult
		if json.Unmarshal(task.Receipt, &receipt) != nil || receipt.Status != "verified" {
			return nil, catalogStateMismatch()
		}
		model, err := s.catalogModel(ctx, input.ModelID)
		if err != nil {
			return nil, err
		}
		view, err := s.GatewayModelSnapshot(ctx, subject, input.ModelID)
		if err != nil {
			return nil, err
		}
		if !model.PublicVisible || model.Revision != receipt.CatalogRevision || view.Revision != receipt.GatewayRevision ||
			!publicRouteMatches(view.Channels, input.SourceChannelID, receipt.PublicChannelID, true) {
			return nil, catalogStateMismatch()
		}
		return receipt, nil
	}
}

type gatewayCatalogAction struct {
	model, revision string
	check           func(gateway.ModelOpsSnapshot) bool
	apply           func() (string, error)
}

func (s *Service) runCatalogGatewayUpdate(ctx context.Context, subject string, task *domain.CatalogUpdate, candidate any) (any, error) {
	id, request := task.ObjectID, task.ID
	bind := func(model, rev string, check func(gateway.ModelOpsSnapshot) bool, apply func() (string, error)) gatewayCatalogAction {
		return gatewayCatalogAction{model, rev, check, apply}
	}
	var action gatewayCatalogAction
	switch in := candidate.(type) {
	case gateway.ModelOpsBillingInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		action = bind(requested, in.ExpectedGatewayRevision, func(v gateway.ModelOpsSnapshot) bool {
			switch in.Mode {
			case "tiered_expr":
				return v.Pricing.BillingMode == in.Mode && v.Pricing.BillingExpr == in.BillingExpr
			case "per_call":
				return in.PriceUSD != nil && v.Pricing.ModelPrice != nil && *v.Pricing.ModelPrice == *in.PriceUSD && v.Pricing.BillingExpr == ""
			default:
				return false
			}
		}, func() (string, error) {
			r, e := s.GatewayBillingApply(ctx, subject, in)
			return r.Revision, e
		})
		if task.Stage == domain.CatalogUpdateBaseline {
			preview, err := s.GatewayBillingPreview(ctx, subject, in)
			if err != nil {
				return nil, err
			}
			if !preview.Validated || preview.CurrentRevision != in.ExpectedGatewayRevision {
				return nil, catalogStateMismatch()
			}
		}
	case gateway.ModelOpsChannelUpdateInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		action = bind(requested, in.ExpectedGatewayRevision, func(v gateway.ModelOpsSnapshot) bool {
			return slices.ContainsFunc(v.Channels, func(c gateway.ModelOpsChannel) bool {
				return c.ID == in.ChannelID && c.Name == in.Name && c.UpstreamModel == in.UpstreamModelID && c.Weight == in.Weight && c.Priority == in.Priority
			})
		}, func() (string, error) { r, e := s.GatewayUpdateChannel(ctx, subject, in); return r.Revision, e })
	case gateway.ModelOpsChannelDisableInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		action = bind(requested, in.ExpectedGatewayRevision, func(v gateway.ModelOpsSnapshot) bool {
			return slices.ContainsFunc(v.Channels, func(c gateway.ModelOpsChannel) bool { return c.ID == in.ChannelID && c.Status == 2 })
		}, func() (string, error) { r, e := s.GatewayDisableChannel(ctx, subject, in); return r.Revision, e })
	case gateway.ModelOpsAliasInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		source, err := s.GatewayModelSnapshot(ctx, subject, in.SourceModelID)
		if err != nil {
			return nil, err
		}
		n := slices.IndexFunc(source.Channels, func(c gateway.ModelOpsChannel) bool { return c.ID == in.SourceChannelID })
		if n < 0 {
			return nil, catalogStateMismatch()
		}
		sourceChannel := source.Channels[n]
		action = bind(requested, in.ExpectedGatewayRevision, func(v gateway.ModelOpsSnapshot) bool {
			return slices.ContainsFunc(v.Channels, func(c gateway.ModelOpsChannel) bool {
				return c.UpstreamModel == sourceChannel.UpstreamModel && c.UpstreamHost == sourceChannel.UpstreamHost && c.CredentialConfigured
			})
		}, func() (string, error) { r, e := s.GatewayAttachAlias(ctx, subject, in); return r.Revision, e })
	case gateway.ModelOpsMetadataInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		action = bind(requested, in.ExpectedGatewayRevision, func(v gateway.ModelOpsSnapshot) bool {
			return v.Metadata.Exists && v.Metadata.Status == in.Status && v.Metadata.Description == in.Description && v.Metadata.Endpoints == in.Endpoints
		}, func() (string, error) { r, e := s.GatewayConfigureMetadata(ctx, subject, in); return r.Revision, e })
	case gateway.ModelOpsLegacyPrepareInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		action = bind(requested, in.ExpectedGatewayRevision, nil, func() (string, error) { r, e := s.PrepareLegacyModel(ctx, subject, in); return r.Revision, e })
	case gateway.ModelOpsLegacyRecoveryInput:
		requested := in.ModelID
		in.ModelID, in.RequestID = id, request
		in.Action = "abort"
		if task.Operation == "model.legacy_rollback" {
			in.Action = "rollback"
		}
		action = bind(requested, in.ExpectedGatewayRevision, nil, func() (string, error) { r, e := s.RecoverLegacyModel(ctx, subject, in); return r.GatewayRevision, e })
	default:
		return nil, domain.NewError(400, "update_operation_invalid", "模型候选类型无效")
	}
	if (action.model != "" && action.model != id) || !modelOpsRevisionPattern.MatchString(action.revision) {
		return nil, catalogStateMismatch()
	}
	if task.Stage == domain.CatalogUpdateReady {
		revision, err := action.apply()
		if err != nil {
			return nil, err
		}
		if !modelOpsRevisionPattern.MatchString(revision) {
			return nil, catalogStateMismatch()
		}
		return map[string]any{"gatewayRevision": revision}, nil
	}
	snapshot, err := s.GatewayModelSnapshot(ctx, subject, id)
	if err != nil {
		return nil, err
	}
	if snapshot.ModelID != id {
		return nil, catalogStateMismatch()
	}
	if task.Stage == domain.CatalogUpdateBaseline {
		if snapshot.Revision != action.revision {
			return nil, catalogStateMismatch()
		}
		return snapshot, nil
	}
	var receipt struct {
		Revision string `json:"gatewayRevision"`
	}
	if json.Unmarshal(task.Receipt, &receipt) != nil || snapshot.Revision != receipt.Revision || (action.check != nil && !action.check(snapshot)) {
		return nil, catalogStateMismatch()
	}
	return map[string]any{"gatewayRevision": snapshot.Revision, "channels": snapshot.Channels, "pricing": snapshot.Pricing, "metadata": snapshot.Metadata, "actualChargeVerified": false}, nil
}
