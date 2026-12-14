package httpapi

import (
	"bytes"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"net/http"
	"strconv"
	"strings"
)

func styleTools() []hubMCPTool {
	type schema = map[string]any
	str := schema{"type": "string"}
	obj := func(fields schema, req ...string) schema {
		if req == nil {
			req = []string{}
		}
		return schema{"type": "object", "additionalProperties": false, "properties": fields, "required": req}
	}
	array := func(item schema) schema { return schema{"type": "array", "items": item} }
	img := obj(schema{"resourceId": str, "itemId": str, "sha256": str}, "resourceId", "itemId", "sha256")
	edit := obj(schema{"image": img, "prompt": str, "model": str}, "image", "prompt", "model")
	shot := obj(schema{"shotId": str, "title": str, "story": str, "base": img, "prompt": str, "model": str, "edit": edit}, "shotId", "title", "base", "model", "prompt")
	def := obj(schema{"styleId": str, "name": str, "version": str, "summary": str, "tags": array(str), "audience": schema{"type": "string", "enum": []string{"vf_org", "hub_members"}}, "cover": img, "source": str, "sourcePrompt": str, "references": array(obj(schema{"title": str, "image": img}, "title", "image")), "shots": array(shot)}, "styleId")
	integer := schema{"type": "integer"}
	tools := []hubMCPTool{}
	for _, spec := range []struct{ op, desc, keys string }{
		{"list", "分页查询风格", ""}, {"get", "读取风格草稿和发布修订", "styleId"}, {"create", "引用已有资产新建风格草稿", "requestId definition"}, {"update", "按修订替换完整风格草稿", "requestId styleId expectedRevision definition"}, {"readiness", "核对镜头、摘要与受众", "styleId"}, {"publish", "发布当前风格快照", "requestId styleId expectedRevision"}, {"withdraw", "撤回风格并保留原资产", "requestId styleId expectedRevision reason"}} {
		props := schema{}
		req := strings.Fields(spec.keys)
		for _, k := range req {
			props[k] = str
			switch k {
			case "definition":
				props[k] = def
			case "expectedRevision":
				props[k] = integer
			}
		}
		if spec.op == "list" {
			props = schema{"q": str, "status": str, "limit": integer, "offset": integer}
		}
		tools = append(tools, hubMCPTool{Name: "style_publish." + spec.op, Description: spec.desc, InputSchema: obj(props, req...)})
	}
	return tools
}
func (s *Server) callStyle(r *http.Request, subject, name string, raw json.RawMessage) (any, error) {
	var fields map[string]json.RawMessage
	var c domain.StyleCommand
	bad := domain.NewError(400, "invalid_arguments", "请核对风格工具参数")
	if len(raw) > maxAssetMetadataBytes || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, bad
	}
	for _, tool := range styleTools() {
		if tool.Name != name {
			continue
		}
		for k := range fields {
			if tool.InputSchema["properties"].(map[string]any)[k] == nil {
				return nil, bad
			}
		}
		for _, k := range tool.InputSchema["required"].([]string) {
			if len(fields[k]) == 0 || string(fields[k]) == "null" {
				return nil, bad
			}
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&c) != nil {
			return nil, bad
		}
		return s.service.Styles(r.Context(), subject, strings.TrimPrefix(name, "style_publish."), c)
	}
	return nil, bad
}
func (s *Server) memberStyles(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.subject(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	c := domain.StyleCommand{ID: r.PathValue("styleID"), Query: q.Get("q")}
	for k, p := range map[string]*int{"limit": &c.Limit, "offset": &c.Offset} {
		if q.Has(k) {
			v, e := strconv.Atoi(q.Get(k))
			if e != nil {
				s.writeError(w, r, domain.NewError(400, "invalid_page", "无效分页"))
				return
			}
			*p = v
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	v, e := s.service.Styles(r.Context(), sub, "member", c)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	writeJSON(w, 200, v)
}
