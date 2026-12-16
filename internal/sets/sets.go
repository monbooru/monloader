// Package sets carries a rule set's life in the config: added from the
// registry, updated, switched, moved, removed, withdrawn, offered as a
// default. Each function changes a *config.Config inside a save and the
// set's copy beside it.
package sets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/shared/fsx"
)

func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func find(c *config.Config, name string) int {
	return slices.IndexFunc(c.RuleSets, func(s config.RuleSet) bool { return s.Name == name })
}

func copyPath(dir, name string) (string, error) {
	if dir == "" || !mapping.ValidCategoryName(name) {
		return "", fmt.Errorf("invalid set name %q", name)
	}
	return filepath.Join(dir, name+".json"), nil
}

func readRules(data []byte) ([]mapping.SetRule, error) {
	var f struct {
		Rules []mapping.SetRule `json:"rules"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return f.Rules, nil
}

// Add copies the registry's file and puts the set last, on.
func Add(c *config.Config, dir, name string, data []byte) error {
	if find(c, name) >= 0 {
		return fmt.Errorf("set %s is already added", name)
	}
	path, err := copyPath(dir, name)
	if err != nil {
		return err
	}
	if _, err := readRules(data); err != nil {
		return fmt.Errorf("set %s: %w", name, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := fsx.WriteFile(path, data); err != nil {
		return err
	}
	c.RuleSets = append(c.RuleSets, config.RuleSet{Name: name, On: true, SHA256: Hash(data)})
	return nil
}

// Changed is an edit of yours on a rule the registry changed too: yours is
// kept, and the dialog shows both.
type Changed struct {
	Edit   config.RuleEdit
	Theirs mapping.SetRule
}

// Report is what an update did to your edits.
type Report struct {
	Dropped []config.RuleEdit
	Both    []Changed
}

func ruleOf(rules []mapping.SetRule, e config.RuleEdit) (mapping.SetRule, bool) {
	i := slices.IndexFunc(rules, func(r mapping.SetRule) bool {
		return r.EditKind() == e.Kind && r.EditSite() == e.Site && r.EditKey() == e.Key
	})
	if i < 0 {
		return mapping.SetRule{}, false
	}
	return rules[i], true
}

// Update replaces the copy and its hash. An edit whose rule is still in the
// set stays; one whose rule is gone is dropped and named.
func Update(c *config.Config, dir, name string, data []byte) (Report, error) {
	var rep Report
	i := find(c, name)
	if i < 0 {
		return rep, fmt.Errorf("set %s is not added", name)
	}
	path, err := copyPath(dir, name)
	if err != nil {
		return rep, err
	}
	next, err := readRules(data)
	if err != nil {
		return rep, fmt.Errorf("set %s: %w", name, err)
	}
	var before []mapping.SetRule
	if old, err := os.ReadFile(path); err == nil {
		before, _ = readRules(old)
	}
	var kept []config.RuleEdit
	for _, e := range c.RuleSets[i].Edits {
		theirs, ok := ruleOf(next, e)
		if !ok {
			rep.Dropped = append(rep.Dropped, e)
			continue
		}
		kept = append(kept, e)
		if mine, had := ruleOf(before, e); had && mine != theirs {
			rep.Both = append(rep.Both, Changed{Edit: e, Theirs: theirs})
		}
	}
	if err := fsx.WriteFile(path, data); err != nil {
		return rep, err
	}
	c.RuleSets[i].Edits = kept
	c.RuleSets[i].SHA256 = Hash(data)
	return rep, nil
}

// Remove deletes the copy and the block; a default removed is not offered
// again.
func Remove(c *config.Config, dir, name string, defaults []string) error {
	i := find(c, name)
	if i < 0 {
		return fmt.Errorf("set %s is not added", name)
	}
	path, err := copyPath(dir, name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	c.RuleSets = slices.Delete(c.RuleSets, i, i+1)
	if slices.Contains(defaults, name) {
		DismissDefault(c, name)
	}
	return nil
}

// Move swaps a set with the one before it, or after it.
func Move(c *config.Config, name string, up bool) {
	i := find(c, name)
	j := i + 1
	if up {
		j = i - 1
	}
	if i < 0 || j < 0 || j >= len(c.RuleSets) {
		return
	}
	c.RuleSets[i], c.RuleSets[j] = c.RuleSets[j], c.RuleSets[i]
}

// Switch turns a set on or off. Turning on a withdrawn set keeps it: the
// next refresh leaves it alone.
func Switch(c *config.Config, name string, on bool, withdrawn bool) {
	if i := find(c, name); i >= 0 {
		c.RuleSets[i].On = on
		if on && withdrawn {
			c.RuleSets[i].Kept = true
		}
	}
}

// Withdraw turns off each added set the registry withdrew, unless you kept
// it; it names those it turned off.
func Withdraw(c *config.Config, withdrawn map[string]string) []string {
	var off []string
	for i, s := range c.RuleSets {
		if _, ok := withdrawn[s.Name]; ok && s.On && !s.Kept {
			c.RuleSets[i].On = false
			off = append(off, s.Name)
		}
	}
	return off
}

// A Line is what a withdrawn set that held skip rules leaves on the queue
// and on Rules until dismissed.
type Line struct {
	Set, Reason string
	Skips       int
}

func (l Line) Text() string {
	if l.Skips == 1 {
		return fmt.Sprintf("Set %s was withdrawn: %s. Its skip rule no longer applies.", l.Set, l.Reason)
	}
	return fmt.Sprintf("Set %s was withdrawn: %s. Its %d skip rules no longer apply.", l.Set, l.Reason, l.Skips)
}

func Lines(c *config.Config, dir string, withdrawn map[string]string) []Line {
	var out []Line
	for _, s := range c.RuleSets {
		reason, ok := withdrawn[s.Name]
		if !ok || s.Kept || s.Seen {
			continue
		}
		path, err := copyPath(dir, s.Name)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rules, _ := readRules(data)
		skips := 0
		for _, r := range rules {
			if r.Skip != "" {
				skips++
			}
		}
		if skips > 0 {
			out = append(out, Line{Set: s.Name, Reason: reason, Skips: skips})
		}
	}
	return out
}

// Dismiss drops a withdrawal's line for good.
func Dismiss(c *config.Config, name string) {
	if i := find(c, name); i >= 0 {
		c.RuleSets[i].Seen = true
	}
}

// Offered are the release's defaults a config that existed before them
// has neither added nor dismissed.
func Offered(c *config.Config, defaults []string) []string {
	var out []string
	for _, d := range defaults {
		if find(c, d) < 0 && !slices.Contains(c.Registry.DismissedDefaults, d) {
			out = append(out, d)
		}
	}
	return out
}

func DismissDefault(c *config.Config, name string) {
	if !slices.Contains(c.Registry.DismissedDefaults, name) {
		c.Registry.DismissedDefaults = append(c.Registry.DismissedDefaults, name)
	}
}
