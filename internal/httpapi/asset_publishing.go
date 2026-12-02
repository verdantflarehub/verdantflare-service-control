package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const maxAssetMetadataBytes = 128 << 10

func (s *Server) assetPublishingMCP(w http.ResponseWriter, r *http.Request) {
	s.serveMCP(w, r, mcpEndpoint{realm: "asset-publishing-mcp", serverName: "verdantflare-asset-publishing", purposes: []string{control.MCPTokenPurposeAsset}, maxBody: maxAssetMetadataBytes, maxBodyMsg: "资产 MCP 仅接受元数据，最多 128 KiB", tools: assetPublishingTools, call: s.callAssetPublishingTool, failure: assetPublishingFailure, failureContext: assetFailureContext})
}
func assetPublishingFailure(e error, _ string) (*domain.Error, bool) {
	var failure *domain.Error
	if errors.As(e, &failure) {
		return failure, failure.Status == 429 || failure.Status >= 500
	}
	return domain.NewError(503, "asset_publishing_unavailable", "服务暂不可用，请用原 requestId 重试或回读原作品"), true
}
func decodeAssetArguments(op string, raw json.RawMessage) (domain.AssetCommand, error) {
	var c domain.AssetCommand
	// Validate each tool's own surface, not the union of all tools' fields.
	properties, ok := assetSchemas()[op]
	if !ok {
		return c, domain.NewError(404, "tool_not_found", "资产工具不存在")
	}
	var fields map[string]json.RawMessage
	if e := json.Unmarshal(raw, &fields); e != nil || fields == nil {
		return c, domain.NewError(400, "invalid_arguments", "参数必须为对象")
	}
	for k := range fields {
		if _, ok := properties[k]; !ok {
			return c, domain.NewError(400, "invalid_arguments", "参数包含不支持字段："+k)
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(&c); e != nil {
		return c, domain.NewError(400, "invalid_arguments", "资产参数无效")
	}
	return c, nil
}
func (s *Server) callAssetPublishingTool(r *http.Request, id control.MCPIdentity, name string, raw json.RawMessage) (any, error) {
	op := strings.TrimPrefix(name, "asset_publish.")
	if op == name {
		return nil, domain.NewError(404, "tool_not_found", "资产工具不存在")
	}
	c, e := decodeAssetArguments(op, raw)
	if e != nil {
		return nil, e
	}
	return s.service.AssetPublishing(r.Context(), domain.AssetActor{Subject: id.Subject, TokenID: id.TokenID, Tool: name}, op, c)
}
func (s *Server) assetPublishingREST(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAssetMetadataBytes))
	if e != nil {
		s.writeError(w, r, domain.NewError(413, "asset_metadata_too_large", "元数据超过 128 KiB"))
		return
	}
	op := r.PathValue("operation")
	c, e := decodeAssetArguments(op, raw)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	v, e := s.service.AssetPublishing(r.Context(), domain.AssetActor{Subject: subject, Tool: "hub." + op}, op, c)
	s.respond(w, r, v, e, http.StatusOK)
}
func (s *Server) assetUpload(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		s.writeError(w, r, domain.NewError(403, "asset_https_required", "上传必须通过 HTTPS"))
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		s.writeError(w, r, domain.NewError(400, "asset_mime_invalid", "Content-Type 无效"))
		return
	}

	var subject, token string
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		identity, e := s.service.AuthenticateMCPToken(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), control.MCPTokenPurposeAsset)
		if e != nil {
			s.writeError(w, r, e)
			return
		}
		subject = identity.Subject
		token = identity.TokenID
	} else {
		var ok bool
		subject, ok = s.subject(w, r)
		if !ok {
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "https://"+r.Host {
			s.writeError(w, r, domain.NewError(403, "asset_origin_forbidden", "不允许跨站上传"))
			return
		}
	}
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(180 * time.Second)
	if e := controller.SetReadDeadline(deadline); e != nil && !errors.Is(e, http.ErrNotSupported) {
		s.writeError(w, r, e)
		return
	}
	if e := controller.SetWriteDeadline(deadline); e != nil && !errors.Is(e, http.ErrNotSupported) {
		s.writeError(w, r, e)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, domain.AssetMaxBytes)
	e := s.service.ReceiveAssetUpload(r.Context(), domain.AssetActor{Subject: subject, TokenID: token, Tool: "upload.put"}, r.PathValue("uploadID"), mediaType, r.ContentLength, r.Body)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	writeJSON(w, 200, map[string]string{"status": "verified"})
}
func (s *Server) assetPreview(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	setAssetMediaDeadline(w)
	v, e := s.service.AssetPublishingPreview(r.Context(), subject, r.PathValue("resourceID"), r.PathValue("role"))
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", v.Mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "preview", time.Time{}, bytes.NewReader(v.Data))
}
func setAssetMediaDeadline(w http.ResponseWriter) {
	c := http.NewResponseController(w)
	d := time.Now().Add(180 * time.Second)
	_ = c.SetReadDeadline(d)
	_ = c.SetWriteDeadline(d)
}
func assetSchemas() map[string]map[string]any {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	fields := func(keys ...string) map[string]any {
		v := map[string]any{}
		for _, k := range keys {
			v[k] = str()
		}
		return v
	}
	base := func(extra ...string) map[string]any {
		v := fields(append([]string{"resourceId", "requestId"}, extra...)...)
		v["expectedRevision"] = map[string]any{"type": "integer", "minimum": 1}
		return v
	}
	metadata := []string{"title", "category", "subjectCategory", "postKind", "prompt", "promptOrigin", "sourceUrl", "sourceAuthor", "engine", "modelName", "aspectRatio", "resolution", "verificationStatus", "mediaOrigin", "analysisSummary", "publicationKind", "rightsStatement", "rightsEvidenceUrl", "audience"}
	patch := fields(metadata...)
	list := fields("q", "mediaType", "status")
	list["offset"] = map[string]any{"type": "integer", "minimum": 0, "default": 0}
	list["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20}
	create := fields(append([]string{"requestId", "mediaType"}, metadata...)...)
	update := base()
	update["patch"] = map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": patch}
	prepare := base("mediaRole", "mime", "sha256")
	prepare["sizeBytes"] = map[string]any{"type": "integer", "minimum": 1, "maximum": domain.AssetMaxBytes}
	prepare["sha256"] = map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"}
	return map[string]map[string]any{"list": list, "get": fields("resourceId"), "readiness": fields("resourceId"), "draft.create": create, "update": update, "upload.prepare": prepare, "upload.status": fields("resourceId", "uploadId"), "item.add": base("uploadId", "title", "label", "stepLabel", "engine", "modelName", "aspectRatio", "resolution"), "publish": base(), "withdraw": base("reason")}
}
func assetPublishingTools(string) []hubMCPTool {
	descriptions := map[string]string{"list": "分页列出官方候选、已发布及已撤回的图片和视频，不含媒体字节。", "get": "回读作品资料、修订、不可变发布快照和最近审计；未知结果先回读。", "draft.create": "用稳定 requestId 创建可缺媒体的候选，不直接公开。", "upload.prepare": "预留单次上传句柄；使用原身份 PUT 原始文件，勿向 MCP 发送 Base64。", "upload.status": "回读上传核验状态；verified 后才能 item.add，重复 PUT 被拒绝。", "item.add": "事务消费 verified 句柄并附加媒体，增加修订；不会自动发布。", "update": "按 expectedRevision 局部修改资料；冲突后先回读合并，不自动覆盖。", "readiness": "只读检查发布所需资料、来源授权和真实媒体。", "publish": "重检后显式发布，持久保存快照；重试必须复用原 requestId。", "withdraw": "按修订撤回并保留媒体与历史。"}
	schemas := assetSchemas()
	tools := []hubMCPTool{}
	for _, op := range []string{"list", "get", "draft.create", "upload.prepare", "upload.status", "item.add", "update", "readiness", "publish", "withdraw"} {
		required := []string{}
		switch op {
		case "list":
		case "get", "readiness":
			required = []string{"resourceId"}
		case "upload.status":
			required = []string{"resourceId", "uploadId"}
		case "draft.create":
			required = []string{"requestId", "mediaType"}
		default:
			required = []string{"resourceId", "expectedRevision", "requestId"}
			if op == "update" {
				required = append(required, "patch")
			}
			if op == "upload.prepare" {
				required = append(required, "mediaRole", "mime", "sizeBytes", "sha256")
			}
			if op == "item.add" {
				required = append(required, "uploadId")
			}
			if op == "withdraw" {
				required = append(required, "reason")
			}
		}
		tools = append(tools, hubMCPTool{Name: "asset_publish." + op, Description: descriptions[op], InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": schemas[op]}})
	}
	return tools
}

func assetFailureContext(raw json.RawMessage) map[string]any {
	var fields struct {
		ResourceID string `json:"resourceId"`
	}
	_ = json.Unmarshal(raw, &fields)
	if fields.ResourceID != "" && len(fields.ResourceID) <= 128 {
		return map[string]any{"resourceId": fields.ResourceID}
	}
	return nil
}
