package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/assetmedia"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func newResourceID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return prefix + "_" + time.Now().UTC().Format("20060102150405")
	}
	return prefix + "_" + hex.EncodeToString(b)
}

func (s *Server) listCreativeResources(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	q := request.URL.Query()
	items, err := s.service.ListCreativeResources(request.Context(), subject, q.Get("media_type"), q.Get("subject_category"))
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getCreativeResource(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	item, err := s.service.GetCreativeResource(request.Context(), subject, request.PathValue("resourceID"))
	s.respond(writer, request, item, err, http.StatusOK)
}

func creativeCacheControl(request *http.Request, sha256Hex string) string {
	if v := strings.TrimSpace(request.URL.Query().Get("v")); len(v) >= 8 && strings.HasPrefix(sha256Hex, v) {
		return "private, max-age=31536000, immutable"
	}
	return "private, no-cache"
}

func writeAccelRedirect(writer http.ResponseWriter, contentType, cacheControl, etag, relPath string) {
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Cache-Control", cacheControl)
	writer.Header().Set("ETag", etag)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.Header().Set("X-Accel-Redirect", "/_media/"+relPath)
	writer.WriteHeader(http.StatusOK)
}

func (s *Server) serveCreativeImage(writer http.ResponseWriter, request *http.Request, fetchMeta func() (domain.CreativeResourceImage, error), fetchFull func() (domain.CreativeResourceImage, error)) {
	setAssetMediaDeadline(writer)
	if creativeMediaDir() != "" {
		meta, err := fetchMeta()
		if err != nil {
			s.writeError(writer, request, err)
			return
		}
		reqW := parseRequestedWidth(request.URL.Query().Get("w"))
		cacheControl := creativeCacheControl(request, meta.SHA256)
		etag := `"` + meta.SHA256 + `"`
		if reqW > 0 {
			etag = `"` + meta.SHA256 + `-w` + strconv.Itoa(reqW) + `"`
		}
		if inm := strings.TrimSpace(request.Header.Get("If-None-Match")); inm != "" && inm == etag {
			writer.Header().Set("Cache-Control", cacheControl)
			writer.Header().Set("ETag", etag)
			writer.WriteHeader(http.StatusNotModified)
			return
		}
		useAccel := request.Header.Get("X-VF-Accel") == "1"
		if reqW > 0 {
			if abs, rel, ok := mediaThumbExists(meta.SHA256, reqW); ok {
				if useAccel {
					writeAccelRedirect(writer, "image/jpeg", cacheControl, etag, rel)
					return
				}
				writer.Header().Set("Content-Type", "image/jpeg")
				writer.Header().Set("Cache-Control", cacheControl)
				writer.Header().Set("ETag", etag)
				writer.Header().Set("X-Content-Type-Options", "nosniff")
				http.ServeFile(writer, request, abs)
				return
			}
			// Thumbnail miss: try reading original from local NVMe first before Postgres
			if blobAbs, _, ok := mediaBlobExists(meta.SHA256); ok {
				if origBytes, rerr := os.ReadFile(blobAbs); rerr == nil && len(origBytes) > 0 {
					mime, data, tEtag := buildThumbnailJPEGContext(request.Context(), meta.SHA256, meta.Mime, origBytes, reqW)
					if useAccel {
						if _, rel, tok := mediaThumbExists(meta.SHA256, reqW); tok {
							writeAccelRedirect(writer, "image/jpeg", cacheControl, tEtag, rel)
							return
						}
					}
					writer.Header().Set("Content-Type", mime)
					writer.Header().Set("Cache-Control", cacheControl)
					writer.Header().Set("ETag", tEtag)
					writer.Header().Set("X-Content-Type-Options", "nosniff")
					writer.WriteHeader(http.StatusOK)
					_, _ = writer.Write(data)
					return
				}
			}
		} else if abs, rel, ok := mediaBlobExists(meta.SHA256); ok {
			if useAccel {
				writeAccelRedirect(writer, meta.Mime, cacheControl, etag, rel)
				return
			}
			writer.Header().Set("Content-Type", meta.Mime)
			writer.Header().Set("Cache-Control", cacheControl)
			writer.Header().Set("ETag", etag)
			writer.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFile(writer, request, abs)
			return
		}
	}
	img, err := fetchFull()
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeMediaBlobToDisk(img.SHA256, img.Data)
	writeCreativeImageResponse(writer, request, img)
}

func (s *Server) serveCreativeVideo(writer http.ResponseWriter, request *http.Request, resourceID string, fetchMeta func() (domain.CreativeResourceImage, error), fetchFull func() (domain.CreativeResourceImage, error)) {
	setAssetMediaDeadline(writer)
	if creativeMediaDir() != "" {
		meta, err := fetchMeta()
		if err != nil {
			s.writeError(writer, request, err)
			return
		}
		cacheControl := creativeCacheControl(request, meta.SHA256)
		etag := `"` + meta.SHA256 + `"`
		if inm := strings.TrimSpace(request.Header.Get("If-None-Match")); inm != "" && inm == etag {
			writer.Header().Set("Cache-Control", cacheControl)
			writer.Header().Set("ETag", etag)
			writer.WriteHeader(http.StatusNotModified)
			return
		}
		if abs, rel, ok := mediaBlobExists(meta.SHA256); ok {
			if request.Header.Get("X-VF-Accel") == "1" {
				writeAccelRedirect(writer, meta.Mime, cacheControl, etag, rel)
				return
			}
			writer.Header().Set("Content-Type", meta.Mime)
			writer.Header().Set("Cache-Control", cacheControl)
			writer.Header().Set("ETag", etag)
			writer.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFile(writer, request, abs)
			return
		}
	}
	vid, err := fetchFull()
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeMediaBlobToDisk(vid.SHA256, vid.Data)
	writeCreativeVideoResponse(writer, request, resourceID, vid)
}

func writeCreativeImageResponse(writer http.ResponseWriter, request *http.Request, img domain.CreativeResourceImage) {
	setAssetMediaDeadline(writer)
	cacheControl := creativeCacheControl(request, img.SHA256)
	writer.Header().Set("Cache-Control", cacheControl)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	mime := img.Mime
	data := img.Data
	etag := `"` + img.SHA256 + `"`
	if reqW := parseRequestedWidth(request.URL.Query().Get("w")); reqW > 0 {
		mime, data, etag = buildThumbnailJPEGContext(request.Context(), img.SHA256, img.Mime, img.Data, reqW)
	}
	if inm := strings.TrimSpace(request.Header.Get("If-None-Match")); inm != "" && inm == etag {
		writer.Header().Set("ETag", etag)
		writer.WriteHeader(http.StatusNotModified)
		return
	}
	writer.Header().Set("Content-Type", mime)
	writer.Header().Set("Cache-Control", cacheControl)
	writer.Header().Set("ETag", etag)
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
}

func (s *Server) getCreativeResourceImage(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	s.serveCreativeImage(
		writer,
		request,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceImageMeta(request.Context(), subject, resourceID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceImage(request.Context(), subject, resourceID)
		},
	)
}

func writeCreativeVideoResponse(writer http.ResponseWriter, request *http.Request, resourceID string, vid domain.CreativeResourceImage) {
	setAssetMediaDeadline(writer)
	cacheControl := creativeCacheControl(request, vid.SHA256)
	writer.Header().Set("Cache-Control", cacheControl)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	etag := `"` + vid.SHA256 + `"`
	if inm := strings.TrimSpace(request.Header.Get("If-None-Match")); inm != "" && inm == etag {
		writer.Header().Set("ETag", etag)
		writer.WriteHeader(http.StatusNotModified)
		return
	}
	writer.Header().Set("Content-Type", vid.Mime)
	writer.Header().Set("ETag", etag)
	writer.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(writer, request, resourceID+".mp4", time.Time{}, bytes.NewReader(vid.Data))
}

func (s *Server) getCreativeResourceVideo(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	s.serveCreativeVideo(
		writer,
		request,
		resourceID,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceVideoMeta(request.Context(), subject, resourceID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceVideo(request.Context(), subject, resourceID)
		},
	)
}

func rewriteResourceURLsForMCP(item domain.CreativeResource) domain.CreativeResource {
	if strings.HasPrefix(item.ImageURL, "/api/control/resources/") {
		item.ImageURL = "/api/control/mcp/resources/" + strings.TrimPrefix(item.ImageURL, "/api/control/resources/")
	}
	if strings.HasPrefix(item.VideoURL, "/api/control/resources/") {
		item.VideoURL = "/api/control/mcp/resources/" + strings.TrimPrefix(item.VideoURL, "/api/control/resources/")
	}
	if len(item.Items) > 0 {
		items := make([]domain.CreativeResourceItem, len(item.Items))
		copy(items, item.Items)
		for i := range items {
			if strings.HasPrefix(items[i].ImageURL, "/api/control/resources/") {
				items[i].ImageURL = "/api/control/mcp/resources/" + strings.TrimPrefix(items[i].ImageURL, "/api/control/resources/")
			}
		}
		item.Items = items
	}
	return item
}

func (s *Server) authenticateMCPResource(w http.ResponseWriter, r *http.Request) (string, bool) {
	secret, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || strings.TrimSpace(secret) == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hub-mcp"`)
		s.writeError(w, r, domain.NewError(401, "mcp_token_required", "缺少 MCP 访问令牌"))
		return "", false
	}
	identity, err := s.service.AuthenticateMCPToken(
		r.Context(),
		strings.TrimSpace(secret),
		control.MCPTokenPurposeApp,
		control.MCPTokenPurposeModel,
		control.MCPTokenPurposeSkill,
	)
	if err != nil {
		var failure *domain.Error
		if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hub-mcp", error="invalid_token"`)
		}
		s.writeError(w, r, err)
		return "", false
	}
	return identity.Subject, true
}

func (s *Server) mcpListCreativeResources(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.authenticateMCPResource(writer, request)
	if !ok {
		return
	}
	q := request.URL.Query()
	items, err := s.service.ListCreativeResources(request.Context(), subject, q.Get("media_type"), q.Get("subject_category"))
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	for i := range items {
		items[i] = rewriteResourceURLsForMCP(items[i])
	}
	writeJSON(writer, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) mcpGetCreativeResource(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.authenticateMCPResource(writer, request)
	if !ok {
		return
	}
	item, err := s.service.GetCreativeResource(request.Context(), subject, request.PathValue("resourceID"))
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, rewriteResourceURLsForMCP(item))
}

func (s *Server) mcpGetCreativeResourceImage(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.authenticateMCPResource(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	s.serveCreativeImage(
		writer,
		request,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceImageMeta(request.Context(), subject, resourceID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceImage(request.Context(), subject, resourceID)
		},
	)
}

func (s *Server) mcpGetCreativeResourceVideo(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.authenticateMCPResource(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	s.serveCreativeVideo(
		writer,
		request,
		resourceID,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceVideoMeta(request.Context(), subject, resourceID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceVideo(request.Context(), subject, resourceID)
		},
	)
}

func (s *Server) mcpGetCreativeResourceItemImage(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.authenticateMCPResource(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	itemID := request.PathValue("itemID")
	s.serveCreativeImage(
		writer,
		request,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceItemImageMeta(request.Context(), subject, resourceID, itemID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceItemImage(request.Context(), subject, resourceID, itemID)
		},
	)
}

func (s *Server) getCreativeResourceItemImage(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	resourceID := request.PathValue("resourceID")
	itemID := request.PathValue("itemID")
	s.serveCreativeImage(
		writer,
		request,
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceItemImageMeta(request.Context(), subject, resourceID, itemID)
		},
		func() (domain.CreativeResourceImage, error) {
			return s.service.GetCreativeResourceItemImage(request.Context(), subject, resourceID, itemID)
		},
	)
}

func (s *Server) setCreativeResourceCover(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	res, err := s.service.SetCreativeResourceCover(request.Context(), subject, request.PathValue("resourceID"), request.PathValue("itemID"))
	s.respond(writer, request, res, err, http.StatusOK)
}

func (s *Server) updateCreativeResource(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input struct {
		Title             string `json:"title"`
		Prompt            string `json:"prompt"`
		SubjectCategory   string `json:"subjectCategory"`
		SubjectCategorySn string `json:"subject_category"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 1<<20)).Decode(&input); err != nil {
		s.writeError(writer, request, domain.NewError(400, "invalid_payload", "请求体格式无效"))
		return
	}
	subj := strings.TrimSpace(input.SubjectCategory)
	if subj == "" {
		subj = strings.TrimSpace(input.SubjectCategorySn)
	}
	res, err := s.service.UpdateCreativeResource(request.Context(), subject, request.PathValue("resourceID"), input.Title, input.Prompt, subj)
	s.respond(writer, request, res, err, http.StatusOK)
}

func (s *Server) deleteCreativeResourceItem(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	res, withdrawn, err := s.service.DeleteCreativeResourceItem(request.Context(), subject, request.PathValue("resourceID"), request.PathValue("itemID"))
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"resource": res, "withdrawn": withdrawn})
}

func (s *Server) withdrawCreativeResource(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	item, err := s.service.WithdrawCreativeResource(request.Context(), subject, request.PathValue("resourceID"))
	s.respond(writer, request, item, err, http.StatusOK)
}

type AssistantAssetOptions struct {
	Service       *control.Service
	Enabled       bool
	ServiceURI    string
	Organizations []string
}

func assistantAssetError(w http.ResponseWriter, err error) {
	var failure *domain.Error
	if errors.As(err, &failure) {
		http.Error(w, failure.Message, failure.Status)
	} else {
		http.Error(w, "asset service unavailable", 503)
	}
}
func registerAssistantResourceRoutes(mux *http.ServeMux, repo any, options ...AssistantAssetOptions) {
	var adapter AssistantAssetOptions
	if len(options) > 0 {
		adapter = options[0]
	}
	enabled := adapter.Enabled && adapter.Service != nil
	resStore, ok := repo.(store.CreativeResourceStore)
	if !ok {
		return
	}
	mux.HandleFunc("POST /internal/assistant/resources", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ResourceID         string `json:"resource_id"`
			OrganizationID     string `json:"organization_id"`
			OwnerSubject       string `json:"owner_subject"`
			Title              string `json:"title"`
			Category           string `json:"category"`
			SubjectCategory    string `json:"subject_category"`
			MediaType          string `json:"media_type"`
			PostKind           string `json:"post_kind"`
			Prompt             string `json:"prompt"`
			PromptOrigin       string `json:"prompt_origin"`
			SourceURL          string `json:"source_url"`
			SourceAuthor       string `json:"source_author"`
			Engine             string `json:"engine"`
			ModelName          string `json:"model_name"`
			AspectRatio        string `json:"aspect_ratio"`
			Resolution         string `json:"resolution"`
			DrivePath          string `json:"drive_path"`
			VerificationStatus string `json:"verification_status"`
			MediaOrigin        string `json:"media_origin"`
			AnalysisSummary    string `json:"analysis_summary"`
			ImageMime          string `json:"image_mime"`
			ImageBase64        string `json:"image_base64"`
			VideoMime          string `json:"video_mime"`
			VideoBase64        string `json:"video_base64"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 40<<20))
		if err := decoder.Decode(&input); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "resource payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid resource payload", http.StatusBadRequest)
			return
		}
		mediaType := strings.TrimSpace(input.MediaType)
		if mediaType == "" {
			switch strings.TrimSpace(input.Category) {
			case "video":
				mediaType = "video"
			case "knowledge":
				mediaType = "knowledge"
			default:
				mediaType = "image"
			}
		}
		var imgBytes []byte
		if rawImg := strings.TrimSpace(input.ImageBase64); rawImg != "" {
			decoded, err := base64.StdEncoding.DecodeString(rawImg)
			if err != nil {
				http.Error(w, "invalid image_base64", http.StatusBadRequest)
				return
			}
			imgBytes = decoded
		}
		if mediaType != "knowledge" && len(imgBytes) == 0 {
			http.Error(w, "invalid image_base64", http.StatusBadRequest)
			return
		}
		resID := strings.TrimSpace(input.ResourceID)
		if resID == "" {
			resID = newResourceID("res")
		}
		orgID := strings.TrimSpace(input.OrganizationID)
		if orgID == "" {
			orgID = "org_verdantflare"
		}
		subjectCat := strings.TrimSpace(input.SubjectCategory)
		validSubjects := map[string]bool{
			"beauty": true, "handsome": true, "animal": true, "white_model": true,
			"skill_oss": true, "director_craft": true, "workflow_guide": true, "industry_model": true, "prompt_library": true,
		}
		if subjectCat != "" && !validSubjects[subjectCat] {
			http.Error(w, "INVALID_SUBJECT_CATEGORY", http.StatusBadRequest)
			return
		}
		if subjectCat == "" {
			if mediaType == "knowledge" {
				subjectCat = "skill_oss"
			} else {
				subjectCat = "beauty"
			}
		}
		resourceInput := domain.CreativeResource{
			ResourceID:         resID,
			OrganizationID:     orgID,
			OwnerSubject:       strings.TrimSpace(input.OwnerSubject),
			Title:              strings.TrimSpace(input.Title),
			Category:           strings.TrimSpace(input.Category),
			SubjectCategory:    subjectCat,
			MediaType:          mediaType,
			PostKind:           strings.TrimSpace(input.PostKind),
			Prompt:             strings.TrimSpace(input.Prompt),
			PromptOrigin:       strings.TrimSpace(input.PromptOrigin),
			SourceURL:          strings.TrimSpace(input.SourceURL),
			SourceAuthor:       strings.TrimSpace(input.SourceAuthor),
			Engine:             strings.TrimSpace(input.Engine),
			ModelName:          strings.TrimSpace(input.ModelName),
			AspectRatio:        strings.TrimSpace(input.AspectRatio),
			Resolution:         strings.TrimSpace(input.Resolution),
			DrivePath:          strings.TrimSpace(input.DrivePath),
			VerificationStatus: strings.TrimSpace(input.VerificationStatus),
			MediaOrigin:        strings.TrimSpace(input.MediaOrigin),
			AnalysisSummary:    strings.TrimSpace(input.AnalysisSummary),
			ImageMime:          strings.TrimSpace(input.ImageMime),
		}
		var created domain.CreativeResource
		var err error
		var video []byte
		if mediaType == "video" || enabled {
			if mediaType == "video" && len(strings.TrimSpace(input.VideoBase64)) > base64.StdEncoding.EncodedLen(24<<20) {
				http.Error(w, "video exceeds 24 MiB", http.StatusRequestEntityTooLarge)
				return
			}
			if input.VideoBase64 != "" {
				video, err = base64.StdEncoding.DecodeString(strings.TrimSpace(input.VideoBase64))
				if err != nil {
					http.Error(w, "invalid video_base64", 400)
					return
				}
			}
			if mediaType == "video" && len(video) == 0 {
				http.Error(w, "missing video content", http.StatusBadRequest)
				return
			}
		}
		if mediaType == "video" {
			resourceInput.VideoMime = strings.TrimSpace(input.VideoMime)
			if resourceInput.VideoMime == "" {
				resourceInput.VideoMime = "video/mp4"
			}
			if !assetmedia.Allowed(resourceInput.VideoMime, "video") {
				http.Error(w, "unsupported video type", http.StatusBadRequest)
				return
			}
			if resourceInput.ImageMime == "" {
				resourceInput.ImageMime = "image/png"
			}
			if !assetmedia.Allowed(resourceInput.ImageMime, "cover") {
				http.Error(w, "unsupported cover type", http.StatusBadRequest)
				return
			}
		}
		if enabled {
			var result domain.AssistantAssetResult
			result, err = adapter.Service.AssistantAssetWrite(r.Context(), adapter.ServiceURI, adapter.Organizations, domain.AssistantAssetCommand{Operation: "create", OrganizationID: orgID, Resource: resourceInput, Image: imgBytes, Video: video, VideoMIME: strings.TrimSpace(input.VideoMime)})
			created = result.Resource
		} else if mediaType == "video" {
			writer, ok := repo.(interface {
				CreateCreativeVideo(context.Context, domain.CreativeResource, []byte, []byte) (domain.CreativeResource, error)
			})
			if !ok {
				http.Error(w, "video storage unavailable", http.StatusServiceUnavailable)
				return
			}
			for _, media := range []struct {
				data []byte
				mime string
			}{{imgBytes, resourceInput.ImageMime}, {video, resourceInput.VideoMime}} {
				sum := sha256.Sum256(media.data)
				if _, err := assetmedia.Verify(r.Context(), bytes.NewReader(media.data), media.mime, int64(len(media.data)), hex.EncodeToString(sum[:])); err != nil {
					assistantAssetError(w, err)
					return
				}
			}
			created, err = writer.CreateCreativeVideo(r.Context(), resourceInput, imgBytes, video)
		} else {
			created, err = resStore.CreateCreativeResource(r.Context(), resourceInput, imgBytes)
		}
		if err != nil {
			if enabled {
				assistantAssetError(w, err)
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		if vB64 := strings.TrimSpace(input.VideoBase64); vB64 != "" && !enabled && mediaType != "video" {
			if vidBytes, vErr := base64.StdEncoding.DecodeString(vB64); vErr == nil && len(vidBytes) > 0 {
				if aErr := resStore.AttachCreativeResourceVideo(r.Context(), created.ResourceID, strings.TrimSpace(input.VideoMime), vidBytes); aErr == nil {
					created.VideoMime = strings.TrimSpace(input.VideoMime)
					if created.VideoMime == "" {
						created.VideoMime = "video/mp4"
					}
					created.VideoURL = "/api/control/resources/" + created.ResourceID + "/video"
				}
			}
		}
		pathPrefix := "/prompts/images/"
		if created.MediaType == "video" {
			pathPrefix = "/prompts/videos/"
		} else if created.MediaType == "knowledge" {
			pathPrefix = "/prompts/knowledge/"
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"resource_id": created.ResourceID,
			"viewer_url":  "https://hub.verdantflare.ai" + pathPrefix + created.ResourceID,
			"resource":    created,
		})
	})

	mux.HandleFunc("POST /internal/assistant/resources/{resourceID}/items", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ItemID      string `json:"item_id"`
			PostKind    string `json:"post_kind"`
			SortOrder   int    `json:"sort_order"`
			StepLabel   string `json:"step_label"`
			Label       string `json:"label"`
			Engine      string `json:"engine"`
			ModelName   string `json:"model_name"`
			AspectRatio string `json:"aspect_ratio"`
			Resolution  string `json:"resolution"`
			EditPrompt  string `json:"edit_prompt"`
			Note        string `json:"note"`
			ImageMime   string `json:"image_mime"`
			ImageBase64 string `json:"image_base64"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
		if err := decoder.Decode(&input); err != nil {
			http.Error(w, "invalid item payload", http.StatusBadRequest)
			return
		}
		imgBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(input.ImageBase64))
		if err != nil || len(imgBytes) == 0 {
			http.Error(w, "invalid image_base64", http.StatusBadRequest)
			return
		}
		itemID := strings.TrimSpace(input.ItemID)
		if itemID == "" {
			itemID = newResourceID("itm")
		}
		itemInput := domain.CreativeResourceItem{
			ItemID:      itemID,
			SortOrder:   input.SortOrder,
			StepLabel:   strings.TrimSpace(input.StepLabel),
			Label:       strings.TrimSpace(input.Label),
			Engine:      strings.TrimSpace(input.Engine),
			ModelName:   strings.TrimSpace(input.ModelName),
			AspectRatio: strings.TrimSpace(input.AspectRatio),
			Resolution:  strings.TrimSpace(input.Resolution),
			EditPrompt:  strings.TrimSpace(input.EditPrompt),
			Note:        strings.TrimSpace(input.Note),
			ImageMime:   strings.TrimSpace(input.ImageMime),
		}
		var appended domain.CreativeResourceItem
		if enabled {
			orgID := strings.TrimSpace(r.URL.Query().Get("org_id"))
			if orgID == "" {
				orgID = domain.AssetOfficialOrganization
			}
			var result domain.AssistantAssetResult
			result, err = adapter.Service.AssistantAssetWrite(r.Context(), adapter.ServiceURI, adapter.Organizations, domain.AssistantAssetCommand{Operation: "append", OrganizationID: orgID, ResourceID: r.PathValue("resourceID"), Item: itemInput, Image: imgBytes, PostKind: strings.TrimSpace(input.PostKind)})
			appended = result.Item
		} else {
			appended, err = resStore.AppendCreativeResourceItem(r.Context(), r.PathValue("resourceID"), strings.TrimSpace(input.PostKind), itemInput, imgBytes)
		}
		if err != nil {
			if enabled {
				assistantAssetError(w, err)
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"item": appended})
	})

	mux.HandleFunc("DELETE /internal/assistant/resources/{resourceID}/items/{itemID}", func(w http.ResponseWriter, r *http.Request) {
		orgID := strings.TrimSpace(r.URL.Query().Get("org_id"))
		if orgID == "" {
			orgID = "org_verdantflare"
		}
		var updated domain.CreativeResource
		var withdrawn bool
		var err error
		if enabled {
			result, e := adapter.Service.AssistantAssetWrite(r.Context(), adapter.ServiceURI, adapter.Organizations, domain.AssistantAssetCommand{Operation: "delete", OrganizationID: orgID, ResourceID: r.PathValue("resourceID"), ItemID: r.PathValue("itemID")})
			updated, withdrawn, err = result.Resource, result.Withdrawn, e
		} else {
			updated, withdrawn, err = resStore.DeleteCreativeResourceItem(r.Context(), orgID, r.PathValue("resourceID"), r.PathValue("itemID"))
		}
		if err != nil {
			if enabled {
				assistantAssetError(w, err)
			} else {
				http.Error(w, err.Error(), http.StatusNotFound)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"resource": updated, "withdrawn": withdrawn})
	})

	mux.HandleFunc("POST /internal/assistant/resources/{resourceID}/withdraw", func(w http.ResponseWriter, r *http.Request) {
		orgID := strings.TrimSpace(r.URL.Query().Get("org_id"))
		if orgID == "" {
			orgID = "org_verdantflare"
		}
		var updated domain.CreativeResource
		var err error
		if enabled {
			result, e := adapter.Service.AssistantAssetWrite(r.Context(), adapter.ServiceURI, adapter.Organizations, domain.AssistantAssetCommand{Operation: "withdraw", OrganizationID: orgID, ResourceID: r.PathValue("resourceID")})
			updated, err = result.Resource, e
		} else {
			updated, err = resStore.WithdrawCreativeResource(r.Context(), orgID, r.PathValue("resourceID"))
		}
		if err != nil {
			if enabled {
				assistantAssetError(w, err)
			} else {
				http.Error(w, err.Error(), http.StatusNotFound)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"resource": updated})
	})
}
