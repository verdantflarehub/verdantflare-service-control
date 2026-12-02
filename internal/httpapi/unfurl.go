package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type unfurlCard struct {
	Kind         string `json:"kind"` // "github" | "x" | "web"
	URL          string `json:"url"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	Image        string `json:"image,omitempty"`
	Avatar       string `json:"avatar,omitempty"`
	SiteName     string `json:"siteName,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Language     string `json:"language,omitempty"`
	Stars        int    `json:"stars,omitempty"`
	Forks        int    `json:"forks,omitempty"`
	AuthorName   string `json:"authorName,omitempty"`
	AuthorHandle string `json:"authorHandle,omitempty"`
	Likes        int    `json:"likes,omitempty"`
	Retweets     int    `json:"retweets,omitempty"`
}

type unfurlCacheEntry struct {
	card      unfurlCard
	expiresAt time.Time
}

var (
	unfurlCacheMu sync.RWMutex
	unfurlCache   = map[string]unfurlCacheEntry{}

	xStatusLinkRe = regexp.MustCompile(`^https?://(?:www\.)?(?:x|twitter)\.com/([A-Za-z0-9_]{1,32})/status/([0-9]+)`)
	metaTagRe     = regexp.MustCompile(`(?is)<meta\s+[^>]*>`)
	metaAttrRe    = regexp.MustCompile(`(?i)([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	htmlTitleRe   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

func isPublicUnfurlHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".svc") {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}

func (s *Server) unfurlLink(writer http.ResponseWriter, request *http.Request) {
	if _, ok := s.subject(writer, request); !ok {
		return
	}
	rawURL := strings.TrimSpace(request.URL.Query().Get("url"))
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !isPublicUnfurlHost(parsed.Hostname()) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"error": "invalid_url"})
		return
	}

	unfurlCacheMu.RLock()
	if cached, ok := unfurlCache[rawURL]; ok && time.Now().Before(cached.expiresAt) {
		unfurlCacheMu.RUnlock()
		writeJSON(writer, http.StatusOK, cached.card)
		return
	}
	unfurlCacheMu.RUnlock()

	card := resolveUnfurlCard(request.Context(), rawURL, parsed)
	unfurlCacheMu.Lock()
	if len(unfurlCache) > 500 {
		unfurlCache = map[string]unfurlCacheEntry{}
	}
	unfurlCache[rawURL] = unfurlCacheEntry{card: card, expiresAt: time.Now().Add(15 * time.Minute)}
	unfurlCacheMu.Unlock()

	writer.Header().Set("Cache-Control", "private, max-age=300")
	writeJSON(writer, http.StatusOK, card)
}

func resolveUnfurlCard(ctx context.Context, rawURL string, parsed *url.URL) unfurlCard {
	if m := githubRepoLinkRe.FindStringSubmatch(rawURL); len(m) >= 3 {
		owner := m[1]
		repo := strings.TrimSuffix(strings.TrimRight(m[2], ".,;:!?)]"), ".git")
		if card, ok := unfurlGitHubRepo(ctx, owner, repo); ok {
			return card
		}
		return unfurlCard{
			Kind:     "github",
			URL:      fmt.Sprintf("https://github.com/%s/%s", owner, repo),
			Title:    fmt.Sprintf("%s/%s", owner, repo),
			SiteName: "GitHub",
			Owner:    owner,
			Repo:     repo,
			Image:    fmt.Sprintf("https://opengraph.githubassets.com/1/%s/%s", owner, repo),
		}
	}
	if m := xStatusLinkRe.FindStringSubmatch(rawURL); len(m) >= 3 {
		if card, ok := unfurlXPost(ctx, m[1], m[2]); ok {
			return card
		}
		return unfurlCard{
			Kind:         "x",
			URL:          fmt.Sprintf("https://x.com/%s/status/%s", m[1], m[2]),
			Title:        "@" + m[1],
			SiteName:     "X",
			AuthorHandle: "@" + m[1],
		}
	}
	return unfurlGenericWeb(ctx, rawURL, parsed)
}

func unfurlGitHubRepo(ctx context.Context, owner, repo string) (unfurlCard, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return unfurlCard{}, false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "VerdantFlare-Hub/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return unfurlCard{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return unfurlCard{}, false
	}
	var gh struct {
		FullName        string `json:"full_name"`
		HTMLURL         string `json:"html_url"`
		Description     string `json:"description"`
		Language        string `json:"language"`
		StargazersCount int    `json:"stargazers_count"`
		ForksCount      int    `json:"forks_count"`
		Owner           struct {
			Login     string `json:"login"`
			AvatarURL string `json:"avatar_url"`
		} `json:"owner"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&gh); err != nil || gh.FullName == "" {
		return unfurlCard{}, false
	}
	return unfurlCard{
		Kind:        "github",
		URL:         gh.HTMLURL,
		Title:       gh.FullName,
		Description: strings.TrimSpace(gh.Description),
		Image:       fmt.Sprintf("https://opengraph.githubassets.com/1/%s/%s", owner, repo),
		Avatar:      gh.Owner.AvatarURL,
		SiteName:    "GitHub",
		Owner:       gh.Owner.Login,
		Repo:        repo,
		Language:    gh.Language,
		Stars:       gh.StargazersCount,
		Forks:       gh.ForksCount,
	}, true
}

func unfurlXPost(ctx context.Context, user, tweetID string) (unfurlCard, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	apiURL := fmt.Sprintf("https://api.fxtwitter.com/%s/status/%s", url.PathEscape(user), url.PathEscape(tweetID))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return unfurlCard{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "VerdantFlare-Hub/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return unfurlCard{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return unfurlCard{}, false
	}
	var fx struct {
		Tweet struct {
			URL      string `json:"url"`
			Text     string `json:"text"`
			Likes    int    `json:"likes"`
			Retweets int    `json:"retweets"`
			Author   struct {
				Name       string `json:"name"`
				ScreenName string `json:"screen_name"`
				AvatarURL  string `json:"avatar_url"`
			} `json:"author"`
			Article *struct {
				Title       string `json:"title"`
				PreviewText string `json:"preview_text"`
				CoverMedia  *struct {
					MediaInfo struct {
						OriginalImgURL string `json:"original_img_url"`
					} `json:"media_info"`
				} `json:"cover_media"`
			} `json:"article"`
			Media *struct {
				Photos []struct {
					URL string `json:"url"`
				} `json:"photos"`
				Videos []struct {
					ThumbnailURL string `json:"thumbnail_url"`
				} `json:"videos"`
			} `json:"media"`
		} `json:"tweet"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&fx); err != nil {
		return unfurlCard{}, false
	}
	tw := fx.Tweet
	handle := tw.Author.ScreenName
	if handle == "" {
		handle = user
	}
	title := tw.Author.Name
	desc := strings.TrimSpace(tw.Text)
	img := ""
	if tw.Article != nil && tw.Article.Title != "" {
		title = tw.Article.Title
		if tw.Article.PreviewText != "" {
			desc = tw.Article.PreviewText
		}
		if tw.Article.CoverMedia != nil {
			img = tw.Article.CoverMedia.MediaInfo.OriginalImgURL
		}
	}
	if img == "" && tw.Media != nil {
		if len(tw.Media.Photos) > 0 {
			img = tw.Media.Photos[0].URL
		} else if len(tw.Media.Videos) > 0 {
			img = tw.Media.Videos[0].ThumbnailURL
		}
	}
	if title == "" {
		title = "@" + handle
	}
	descRunes := []rune(desc)
	if len(descRunes) > 220 {
		desc = string(descRunes[:220]) + "…"
	}
	canonical := tw.URL
	if canonical == "" {
		canonical = fmt.Sprintf("https://x.com/%s/status/%s", handle, tweetID)
	}
	return unfurlCard{
		Kind:         "x",
		URL:          canonical,
		Title:        title,
		Description:  desc,
		Image:        img,
		Avatar:       tw.Author.AvatarURL,
		SiteName:     "X",
		AuthorName:   tw.Author.Name,
		AuthorHandle: "@" + handle,
		Likes:        tw.Likes,
		Retweets:     tw.Retweets,
	}, true
}

func unfurlGenericWeb(ctx context.Context, rawURL string, parsed *url.URL) unfurlCard {
	fallback := unfurlCard{
		Kind:     "web",
		URL:      rawURL,
		Title:    parsed.Hostname(),
		SiteName: parsed.Hostname(),
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fallback
	}
	req.Header.Set("User-Agent", "VerdantFlare-Hub/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fallback
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return fallback
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return fallback
	}
	htmlText := string(bodyBytes)
	meta := map[string]string{}
	for _, tag := range metaTagRe.FindAllString(htmlText, 80) {
		attrs := map[string]string{}
		for _, m := range metaAttrRe.FindAllStringSubmatch(tag, -1) {
			k := strings.ToLower(m[1])
			v := m[2]
			if v == "" {
				v = m[3]
			}
			attrs[k] = html.UnescapeString(strings.TrimSpace(v))
		}
		key := strings.ToLower(attrs["property"])
		if key == "" {
			key = strings.ToLower(attrs["name"])
		}
		if key != "" && attrs["content"] != "" {
			meta[key] = attrs["content"]
		}
	}
	title := meta["og:title"]
	if title == "" {
		title = meta["twitter:title"]
	}
	if title == "" {
		if tm := htmlTitleRe.FindStringSubmatch(htmlText); len(tm) > 1 {
			title = html.UnescapeString(strings.TrimSpace(tm[1]))
		}
	}
	if title == "" {
		title = parsed.Hostname()
	}
	desc := meta["og:description"]
	if desc == "" {
		desc = meta["description"]
	}
	img := meta["og:image"]
	if img == "" {
		img = meta["twitter:image"]
	}
	site := meta["og:site_name"]
	if site == "" {
		site = parsed.Hostname()
	}
	return unfurlCard{
		Kind:        "web",
		URL:         rawURL,
		Title:       title,
		Description: desc,
		Image:       img,
		SiteName:    site,
	}
}
