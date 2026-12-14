package domain

import (
	"net/url"
	"regexp"
	"strings"
)

type StyleImage struct {
	ResourceID string `json:"resourceId"`
	ItemID     string `json:"itemId"`
	SHA        string `json:"sha256"`
}
type StyleReference struct {
	Title string     `json:"title"`
	Image StyleImage `json:"image"`
}
type StyleEdit struct {
	Image  StyleImage `json:"image"`
	Prompt string     `json:"prompt"`
	Model  string     `json:"model"`
}
type StyleShot struct {
	ID     string     `json:"shotId"`
	Title  string     `json:"title"`
	Story  string     `json:"story,omitempty"`
	Base   StyleImage `json:"base"`
	Model  string     `json:"model"`
	Prompt string     `json:"prompt"`
	Edit   *StyleEdit `json:"edit,omitempty"`
}
type StyleDefinition struct {
	ID           string           `json:"styleId"`
	Name         string           `json:"name"`
	Tags         []string         `json:"tags"`
	Summary      string           `json:"summary"`
	Version      string           `json:"version"`
	Audience     string           `json:"audience"`
	Cover        StyleImage       `json:"cover"`
	Source       string           `json:"source,omitempty"`
	SourcePrompt string           `json:"sourcePrompt,omitempty"`
	References   []StyleReference `json:"references,omitempty"`
	Shots        []StyleShot      `json:"shots"`
}
type StyleCommand struct {
	ID         string           `json:"styleId"`
	RequestID  string           `json:"requestId"`
	Revision   int64            `json:"expectedRevision"`
	Definition *StyleDefinition `json:"definition"`
	Reason     string           `json:"reason"`
	Query      string           `json:"q"`
	Status     string           `json:"status"`
	Limit      int              `json:"limit"`
	Offset     int              `json:"offset"`
}

var StyleKey = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,95}$")
var styleDigest = regexp.MustCompile("^[a-f0-9]{64}$")
var stylePart = regexp.MustCompile("^[A-Za-z0-9_-]{1,160}$")

func (d StyleDefinition) Images() []StyleImage {
	refs := []StyleImage{d.Cover}
	for _, r := range d.References {
		refs = append(refs, r.Image)
	}
	for _, s := range d.Shots {
		refs = append(refs, s.Base)
		if s.Edit != nil {
			refs = append(refs, s.Edit.Image)
		}
	}
	return refs
}
func (d StyleDefinition) Issues() []string {
	issues := []string{}
	check := func(ok bool, key string) {
		if !ok {
			issues = append(issues, key)
		}
	}
	filled := func(s string) bool { return strings.TrimSpace(s) != "" }
	check(StyleKey.MatchString(d.ID), "styleId")
	check(filled(d.Name), "name")
	check(filled(d.Summary), "summary")
	check(filled(d.Version), "version")
	check(d.Audience == "vf_org" || d.Audience == "hub_members", "audience")
	if d.Source != "" {
		u, e := url.Parse(d.Source)
		check(e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil, "source")
	}
	check(len(d.Shots) > 0, "shots")
	seen := map[string]bool{}
	for _, s := range d.Shots {
		check(filled(s.ID) && !seen[s.ID] && filled(s.Title) && filled(s.Prompt) && filled(s.Model), "shot:"+s.ID)
		seen[s.ID] = true
		if x := s.Edit; x != nil {
			check(filled(x.Model) && filled(x.Prompt) && x.Image.SHA != s.Base.SHA, "edit:"+s.ID)
		}
	}
	for _, r := range d.References {
		check(filled(r.Title), "reference.title")
	}
	for _, i := range d.Images() {
		check(styleDigest.MatchString(i.SHA) && stylePart.MatchString(i.ItemID) && stylePart.MatchString(i.ResourceID), "image:"+i.ItemID)
	}
	return issues
}
