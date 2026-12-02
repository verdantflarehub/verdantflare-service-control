package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var githubRepoLinkRe = regexp.MustCompile(`https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)`)

func knowledgeCategoryLabel(code string) string {
	switch code {
	case "skill_oss":
		return "开源/Skill"
	case "director_craft":
		return "导演/制作"
	case "workflow_guide":
		return "工作流/教程"
	case "industry_model":
		return "行业/模型"
	case "prompt_library":
		return "提示词词库"
	default:
		return "知识库"
	}
}

func (s *Server) publicKnowledgeOGHTML(writer http.ResponseWriter, request *http.Request) {
	resID := strings.TrimSpace(request.PathValue("resourceID"))
	item, _, err := s.service.GetPublicKnowledgeOG(request.Context(), resID)
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "VerdantFlare 知识库"
	}
	catLabel := knowledgeCategoryLabel(item.SubjectCategory)
	ogTitle := fmt.Sprintf("[%s] %s", catLabel, title)
	desc := strings.TrimSpace(item.AnalysisSummary)
	if desc == "" {
		desc = strings.TrimSpace(item.Prompt)
	}
	descRunes := []rune(strings.Join(strings.Fields(desc), " "))
	if len(descRunes) > 180 {
		desc = string(descRunes[:180]) + "…"
	} else {
		desc = string(descRunes)
	}
	canonicalURL := "https://hub.verdantflare.ai/prompts/knowledge/" + item.ResourceID
	ogImageURL := "https://hub.verdantflare.ai/api/control/public/knowledge/" + item.ResourceID + "/og.png"

	doc := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<title>%s - VerdantFlare 知识库</title>
<meta name="description" content="%s" />
<meta property="og:type" content="article" />
<meta property="og:site_name" content="VerdantFlare 知识库" />
<meta property="og:title" content="%s" />
<meta property="og:description" content="%s" />
<meta property="og:url" content="%s" />
<meta property="og:image" content="%s" />
<meta property="og:image:width" content="1280" />
<meta property="og:image:height" content="640" />
<meta name="twitter:card" content="summary_large_image" />
<meta name="twitter:title" content="%s" />
<meta name="twitter:description" content="%s" />
<meta name="twitter:image" content="%s" />
<link rel="canonical" href="%s" />
</head>
<body>
<h1>%s</h1>
<p>%s</p>
<p><a href="%s">在 VerdantFlare 知识库中阅读全文</a></p>
</body>
</html>`,
		html.EscapeString(title),
		html.EscapeString(desc),
		html.EscapeString(ogTitle),
		html.EscapeString(desc),
		html.EscapeString(canonicalURL),
		html.EscapeString(ogImageURL),
		html.EscapeString(ogTitle),
		html.EscapeString(desc),
		html.EscapeString(ogImageURL),
		html.EscapeString(canonicalURL),
		html.EscapeString(ogTitle),
		html.EscapeString(desc),
		html.EscapeString(canonicalURL),
	)
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "public, max-age=300")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(doc))
}

func fetchGithubSocialCard(ctx context.Context, prompt string) ([]byte, string, bool) {
	m := githubRepoLinkRe.FindStringSubmatch(prompt)
	if len(m) < 3 {
		return nil, "", false
	}
	owner := m[1]
	repo := strings.TrimSuffix(strings.TrimRight(m[2], ".,;:!?)]"), ".git")
	ogURL := fmt.Sprintf("https://opengraph.githubassets.com/1/%s/%s", owner, repo)
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ogURL, nil)
	if err != nil {
		return nil, "", false
	}
	req.Header.Set("User-Agent", "VerdantFlare-Control/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	mime := resp.Header.Get("Content-Type")
	if mime == "" {
		mime = "image/png"
	}
	return data, mime, true
}

func renderFallbackKnowledgeOGPNG() []byte {
	const w, h = 1280, 640
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if y >= h-20 {
				img.SetRGBA(x, y, color.RGBA{R: 8, G: 126, B: 96, A: 255})
				continue
			}
			t := float64(x+y) / float64(w+h)
			r := uint8(255 - t*16)
			g := uint8(255 - t*6)
			b := uint8(255 - t*12)
			if x%36 == 0 && y%36 == 0 {
				r, g, b = 215, 228, 223
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	for y := 88; y < h-108; y++ {
		for x := 84; x < 98; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 8, G: 126, B: 96, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func (s *Server) publicKnowledgeOGImage(writer http.ResponseWriter, request *http.Request) {
	resID := strings.TrimSpace(request.PathValue("resourceID"))
	item, img, err := s.service.GetPublicKnowledgeOG(request.Context(), resID)
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	if len(img.Data) > 0 {
		mime := img.Mime
		if mime == "" {
			mime = "image/png"
		}
		writer.Header().Set("Content-Type", mime)
		writer.Header().Set("Cache-Control", "public, max-age=3600")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write(img.Data)
		return
	}
	if ghBytes, ghMime, ok := fetchGithubSocialCard(request.Context(), item.Prompt); ok {
		writer.Header().Set("Content-Type", ghMime)
		writer.Header().Set("Cache-Control", "public, max-age=3600")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write(ghBytes)
		return
	}
	fallback := renderFallbackKnowledgeOGPNG()
	writer.Header().Set("Content-Type", "image/png")
	writer.Header().Set("Cache-Control", "public, max-age=600")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(fallback)
}
