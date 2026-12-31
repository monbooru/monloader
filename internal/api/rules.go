package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/groups"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
)

func (h *Handler) tagRules(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("tag"))
	if name == "" {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "tag is required")
		return
	}
	sites, builtin := h.rulesSites()
	httpx.WriteJSON(w, http.StatusOK, h.rulesFor(sites, builtin, r.URL.Query().Get("category"), name))
}

func (h *Handler) tagRulesBatch(w http.ResponseWriter, r *http.Request) {
	var body loader.TagRulesRequest
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	if len(body.Names) == 0 || len(body.Names) > loader.MaxRuleNames {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, fmt.Sprintf("names must hold 1 to %d tags", loader.MaxRuleNames))
		return
	}
	sites, builtin := h.rulesSites()
	results := make([]loader.TagRules, 0, len(body.Names))
	for _, n := range body.Names {
		name := strings.TrimSpace(n.Tag)
		if name == "" {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "every name needs a tag")
			return
		}
		results = append(results, h.rulesFor(sites, builtin, n.Category, name))
	}
	httpx.WriteJSON(w, http.StatusOK, loader.TagRulesBatch{Results: results})
}

// taggerRules are the tagger rules of the rule sets that are on, for
// monbooru to lay between a tagger's stock rules and yours, and those of
// yours a group switched off, for it to leave out.
func (h *Handler) taggerRules(w http.ResponseWriter, r *http.Request) {
	f, _, err := groups.Read(groups.Path(h.mapper.SetsPath()))
	if err != nil {
		logx.Warnf("rules: the groups could not be read: %v", err)
		httpx.WriteError(w, http.StatusInternalServerError, monwire.CodeInternal, "the groups could not be read: "+err.Error())
		return
	}
	out := loader.TaggerRules{Rules: []loader.TaggerRule{}}
	for _, t := range h.mapper.SetTaggerRules() {
		out.Rules = append(out.Rules, loader.TaggerRule{Set: t.Set, Tagger: t.Tagger, Label: t.Label, Category: t.Category, Name: t.Rename})
	}
	for _, g := range f.Groups {
		for _, m := range g.Rules {
			if g.Off && m.Kind == groups.KindTagger {
				out.Off = append(out.Off, loader.TaggerOff{Tagger: m.Site, Label: m.Key, Group: g.Name})
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// The sites listed are the ones the settings tables show and the ones the
// history and the watches reached, then the PTR.
func (h *Handler) rulesSites() ([]string, map[string]bool) {
	cfg := h.cfg.Current()
	names := map[string]bool{}
	for _, site := range cfg.Sites {
		if site.HasUserData() {
			names[site.Name] = true
		}
	}
	for _, cat := range h.mapper.CustomCategories() {
		names[cat] = true
	}
	for _, site := range h.mapper.SetSites() {
		names[site] = true
	}
	builtin := map[string]bool{}
	jobs, _ := h.queue.List(queue.ListOptions{OmitItems: true})
	for _, j := range jobs {
		if !names[j.Site] {
			builtin[j.Site] = true
		}
	}
	for _, wt := range h.queue.Watches() {
		if !names[wt.Last.Site] {
			builtin[wt.Last.Site] = true
		}
	}
	delete(builtin, "")
	for n := range builtin {
		names[n] = true
	}
	delete(names, config.SitePTR)
	sites := slices.Sorted(maps.Keys(names))
	return append(sites, config.SitePTR), builtin
}

func (h *Handler) rulesFor(sites []string, builtin map[string]bool, category, name string) loader.TagRules {
	category = cmp.Or(strings.TrimSpace(category), "general")
	rules := h.mapper.TagRules(category, name, sites)
	for i, s := range rules.Sites {
		rules.Sites[i].Kind = loader.KindLookup
		if s.Site != config.SitePTR {
			rules.Sites[i].Kind = h.siteView(s.Site).Kind
		}
		rules.Sites[i].Builtin = builtin[s.Site]
	}
	return rules
}
