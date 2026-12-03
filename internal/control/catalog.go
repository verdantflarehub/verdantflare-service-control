package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const modelIconPathPrefix = "/api/control/public/model-icons/"
const maxModelIconBytes = 1 << 20

var modelIconDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type ModelProviderIconUpload struct {
	ProviderIconURL string `json:"providerIconUrl"`
	SHA256          string `json:"sha256"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
}

func InvalidModelIconUpload() error {
	return domain.NewError(400, "model_icon_invalid", "请上传不超过 1 MiB、尺寸为 16～4096 像素的 PNG 或 JPEG 图片")
}

func (s *Service) UploadModelProviderIcon(ctx context.Context, subject string, data []byte) (ModelProviderIconUpload, error) {
	if err := s.requireOperationsRole(ctx, subject, "api_ops_admin"); err != nil {
		return ModelProviderIconUpload{}, err
	}
	if len(data) == 0 || len(data) > maxModelIconBytes {
		return ModelProviderIconUpload{}, InvalidModelIconUpload()
	}
	contentType := http.DetectContentType(data)
	if contentType != "image/png" && contentType != "image/jpeg" {
		return ModelProviderIconUpload{}, InvalidModelIconUpload()
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") || config.Width < 16 || config.Height < 16 || config.Width > 4096 || config.Height > 4096 ||
		(format == "png" && contentType != "image/png") || (format == "jpeg" && contentType != "image/jpeg") {
		return ModelProviderIconUpload{}, InvalidModelIconUpload()
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return ModelProviderIconUpload{}, InvalidModelIconUpload()
	}
	digest := sha256.Sum256(data)
	icon := domain.ModelProviderIcon{SHA256: hex.EncodeToString(digest[:]), ContentType: contentType, Data: data, Width: config.Width, Height: config.Height}
	if err := s.repository.PutModelProviderIcon(ctx, icon); err != nil {
		return ModelProviderIconUpload{}, err
	}
	return ModelProviderIconUpload{ProviderIconURL: modelIconPathPrefix + icon.SHA256, SHA256: icon.SHA256, Width: icon.Width, Height: icon.Height}, nil
}

func (s *Service) ModelProviderIcon(ctx context.Context, digest string) (domain.ModelProviderIcon, error) {
	if !modelIconDigestPattern.MatchString(digest) {
		return domain.ModelProviderIcon{}, domain.NewError(404, "model_icon_not_found", "模型图标不存在")
	}
	return s.repository.ModelProviderIcon(ctx, digest)
}

func (s *Service) validateProviderIconReference(ctx context.Context, iconURL string) error {
	if !strings.HasPrefix(iconURL, modelIconPathPrefix) {
		return nil
	}
	_, err := s.ModelProviderIcon(ctx, strings.TrimPrefix(iconURL, modelIconPathPrefix))
	if err != nil {
		return domain.NewError(400, "provider_icon_url_invalid", "上传的提供方图标不存在，请重新上传")
	}
	return nil
}

func (s *Service) PublicCatalog(ctx context.Context) (domain.PublicCatalog, error) {
	catalog, err := s.repository.PublicCatalog(ctx)
	if err != nil || len(catalog.Models) == 0 {
		return catalog, err
	}
	available, err := s.gatewayModels(ctx)
	if err != nil {
		return domain.PublicCatalog{}, err
	}
	filtered := make([]domain.PublicModel, 0, len(catalog.Models))
	for _, item := range catalog.Models {
		if _, ok := available[item.ID]; ok {
			filtered = append(filtered, item)
		}
	}
	catalog.Models = filtered
	return catalog, nil
}

func (s *Service) GuestCatalog(ctx context.Context) (domain.GuestCatalog, error) {
	public, err := s.PublicCatalog(ctx)
	if err != nil {
		return domain.GuestCatalog{}, err
	}
	// An empty organization has no entitlements. ListApps applies the existing
	// Listed/public publication gate; project only editorial fields below.
	listed, err := s.repository.ListApps(ctx, "")
	if err != nil {
		return domain.GuestCatalog{}, err
	}
	result := domain.GuestCatalog{Models: public.Models, Apps: make([]domain.GuestApp, 0, len(listed))}
	for _, app := range listed {
		if app.Channel != "Listed" && !app.PublicVisible {
			continue
		}
		result.Apps = append(result.Apps, domain.GuestApp{
			ID: app.ID, Name: app.Name, Category: app.Category, Summary: app.Summary,
			Version: app.Version, Channel: app.Channel, Developer: app.Developer,
			Description: app.Description, Brand: app.Brand, IconRef: app.IconRef,
			SortOrder: app.SortOrder, IconURL: app.PublicIconURL, Showcase: app.Showcase,
		})
	}
	return result, nil
}

func (s *Service) gatewayModels(ctx context.Context) (map[string]struct{}, error) {
	if s.modelGateway == nil {
		return nil, domain.NewError(503, "model_gateway_unconfigured", "模型网关目录尚未配置")
	}
	models, err := s.modelGateway.ListModels(ctx)
	if err != nil {
		return nil, domain.NewError(503, "model_gateway_unavailable", "暂时无法核验模型网关目录")
	}
	return models, nil
}

func (s *Service) publishedGatewayModels(ctx context.Context) ([]domain.PublicModel, error) {
	models, err := s.repository.ListManagedModels(ctx)
	if err != nil {
		return nil, err
	}
	published := make([]domain.PublicModel, 0, len(models))
	for _, item := range models {
		if item.PublicVisible {
			published = append(published, item)
		}
	}
	if len(published) == 0 {
		return published, nil
	}
	available, err := s.gatewayModels(ctx)
	if err != nil {
		return nil, err
	}
	filtered := published[:0]
	for _, item := range published {
		if _, ok := available[item.ID]; ok {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

func (s *Service) ListGatewayModels(ctx context.Context, subject string) ([]string, error) {
	if err := s.requireOperationsRole(ctx, subject, "api_ops_admin"); err != nil {
		return nil, err
	}
	available, err := s.gatewayModels(ctx)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(available))
	for id := range available {
		models = append(models, id)
	}
	sort.Strings(models)
	return models, nil
}

func (s *Service) ListManagedModels(ctx context.Context, subject string) ([]domain.PublicModel, error) {
	if err := s.requireOperationsRole(ctx, subject, "api_ops_admin"); err != nil {
		return nil, err
	}
	return s.repository.ListManagedModels(ctx)
}

func validatePublicModel(model domain.PublicModel) error {
	if model.ProviderIconURL != "" {
		if strings.HasPrefix(model.ProviderIconURL, modelIconPathPrefix) {
			if !modelIconDigestPattern.MatchString(strings.TrimPrefix(model.ProviderIconURL, modelIconPathPrefix)) {
				return domain.NewError(400, "provider_icon_url_invalid", "上传的提供方图标地址无效")
			}
		} else {
			parsed, err := url.Parse(model.ProviderIconURL)
			if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || len(model.ProviderIconURL) > 2048 {
				return domain.NewError(400, "provider_icon_url_invalid", "提供方图标必须是无凭据的 HTTPS 图片地址或上传后的同源地址")
			}
		}
	}
	if model.ExperienceMode != "" && model.ExperienceMode != "chat" {
		return domain.NewError(400, "experience_mode_invalid", "不支持该模型体验方式")
	}
	if model.ExperienceMode != "" && !model.PublicVisible {
		return domain.NewError(400, "experience_requires_publication", "开启在线体验前必须先上架模型")
	}
	if !appIDPattern.MatchString(model.ID) || utf8.RuneCountInString(strings.TrimSpace(model.Name)) < 2 || strings.TrimSpace(model.Provider) == "" || strings.TrimSpace(model.Summary) == "" || len(model.Categories) == 0 {
		return domain.NewError(400, "public_model_invalid", "模型 ID、名称、提供方、简介与类别不能为空")
	}
	for _, field := range []string{model.Name, model.Provider, model.Summary, model.Context, model.MaxInput, model.MaxOutput, model.InputPrice, model.OutputPrice, model.CachePrice, model.PriceUnit} {
		if utf8.RuneCountInString(field) > 500 {
			return domain.NewError(400, "public_model_too_long", "模型字段不能超过 500 字符")
		}
	}
	for _, category := range model.Categories {
		if strings.TrimSpace(category) == "" {
			return domain.NewError(400, "public_model_invalid", "模型类别不能为空")
		}
	}
	if (model.InputPrice != "" || model.OutputPrice != "" || model.CachePrice != "") && strings.TrimSpace(model.PriceUnit) == "" {
		return domain.NewError(400, "price_unit_required", "填写公开报价时必须填写单位")
	}
	return nil
}

func (s *Service) CreateManagedModel(ctx context.Context, subject string, model domain.PublicModel) (domain.PublicModel, error) {
	if err := s.requireOperationsRole(ctx, subject, "api_ops_admin"); err != nil {
		return domain.PublicModel{}, err
	}
	model.ID = strings.TrimSpace(model.ID)
	if model.ExperienceMode != "" || model.PublicVisible {
		return domain.PublicModel{}, domain.NewError(400, "model_draft_required", "新模型须先创建草稿，再通过受控上架流程公开")
	}
	if err := validatePublicModel(model); err != nil {
		return domain.PublicModel{}, err
	}
	if err := s.validateProviderIconReference(ctx, model.ProviderIconURL); err != nil {
		return domain.PublicModel{}, err
	}
	return s.repository.CreateManagedModel(ctx, model)
}

func (s *Service) UpdateManagedModel(ctx context.Context, subject, id string, model domain.PublicModel) (domain.PublicModel, error) {
	return s.updateManagedModel(ctx, subject, id, model, nil)
}

func (s *Service) updateManagedModel(ctx context.Context, subject, id string, model domain.PublicModel, revision *int) (domain.PublicModel, error) {
	if err := s.requireOperationsRole(ctx, subject, "api_ops_admin"); err != nil {
		return domain.PublicModel{}, err
	}
	if err := s.requireCatalogAction(ctx, subject, "model.editorial"); err != nil {
		return domain.PublicModel{}, err
	}
	model.ID = id
	if model.PublicVisible {
		managed, err := s.repository.ListManagedModels(ctx)
		if err != nil {
			return domain.PublicModel{}, err
		}
		for _, current := range managed {
			if current.ID == id && !current.PublicVisible {
				return domain.PublicModel{}, domain.NewError(409, "MODEL_PUBLISH_FLOW_REQUIRED", "模型公开须经受控上架流程")
			}
		}
	}
	if err := validatePublicModel(model); err != nil {
		return domain.PublicModel{}, err
	}
	if err := s.validateProviderIconReference(ctx, model.ProviderIconURL); err != nil {
		return domain.PublicModel{}, err
	}
	if model.PublicVisible || model.ExperienceMode != "" {
		available, err := s.gatewayModels(ctx)
		if err != nil {
			return domain.PublicModel{}, err
		}
		if _, ok := available[id]; !ok {
			return domain.PublicModel{}, domain.NewError(409, "model_gateway_missing", "模型未出现在网关可用列表，不能上架")
		}
		if model.ExperienceMode == "chat" {
			chatModels, err := s.modelGateway.ListChatModels(ctx)
			if err != nil {
				return domain.PublicModel{}, domain.NewError(503, "model_gateway_unavailable", "暂时无法核验模型对话端点")
			}
			if _, ok := chatModels[id]; !ok {
				return domain.PublicModel{}, domain.NewError(409, "model_chat_unsupported", "该模型未提供 OpenAI 对话端点，不能开放文本体验")
			}
		}
	}
	if revision != nil {
		return s.repository.UpdateManagedModelCAS(ctx, id, *revision, model)
	}
	return s.repository.UpdateManagedModel(ctx, id, model)
}
