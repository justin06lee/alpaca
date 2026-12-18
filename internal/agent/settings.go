package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The settings tools let the model read and change the llama.cpp settings
// of the model it runs on — the context size, the sampling, the GPU split —
// through the same server API the settings panel uses. They are sent only
// with a prompt the user allowed them on, and a change still goes through
// the permission mode like any edit.
const (
	ToolGetSettings = "get_settings"
	ToolSetSettings = "set_settings"
)

// IsSettingsTool reports one of the settings tools.
func IsSettingsTool(name string) bool {
	return name == ToolGetSettings || name == ToolSetSettings
}

// SettingsAccess reaches the server's settings for the chat's model.
type SettingsAccess interface {
	Settings(ctx context.Context) (settings.View, error)
	// UpdateSettings changes this model's settings, or every model's when
	// allModels is set.
	UpdateSettings(ctx context.Context, allModels bool, set map[string]string, unset []string) (settings.View, error)
}

// SettingsTools are the declarations sent with a prompt that allows them.
func SettingsTools() []client.Tool {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return []client.Tool{
		{Type: "function", Function: client.ToolFunction{
			Name: ToolGetSettings,
			Description: "List the llama.cpp settings of the model you are running on: each key, its current value, " +
				"where that value comes from, and what it accepts. Pass keys to see only some.",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"keys": map[string]any{"type": "array", "items": str("A setting key, such as temperature or ctx-size."),
					"description": "Only these settings. Leave out for all of them."},
			}},
		}},
		{Type: "function", Function: client.ToolFunction{
			Name: ToolSetSettings,
			Description: "Change llama.cpp settings, only as the user asked in this message. Keys are llama.cpp's own " +
				"(temperature, top-k, ctx-size, n-gpu-layers, flash-attn…); call get_settings first to see them. " +
				"Context and GPU settings restart the model on the next message; sampling settings apply at once.",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"set": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"},
					"description": `Settings to change, key to value, as strings: {"temperature": "0.7", "ctx-size": "16384"}.`},
				"unset": map[string]any{"type": "array", "items": str("A setting key."),
					"description": "Settings to clear back to the default."},
				"scope": map[string]any{"type": "string", "enum": []string{"model", "all"},
					"description": "model (the default) changes only this model; all changes every model."},
			}},
		}},
	}
}

// PlanSettings works out a settings call. allowed is whether the user let
// the model change settings on this prompt; without it the call goes back
// refused, whatever the model thought it was told.
func PlanSettings(call client.ToolCall, allowed bool) Plan {
	p := Plan{call: call, Title: call.Function.Name}
	if err := json.Unmarshal([]byte(argsText(call.Function.Arguments)), &p.args); err != nil {
		p.Err = fmt.Errorf("the arguments are not a JSON object: %v", err)
		return p
	}
	if !allowed {
		p.Err = fmt.Errorf("the user has not allowed changes to the settings on this message; " +
			"tell them what you would change and that they can allow it for a message with ctrl+x")
		return p
	}
	switch call.Function.Name {
	case ToolGetSettings:
		p.Title = "read the settings"
		if keys := stringList(p.args["keys"]); len(keys) > 0 {
			p.Title += " " + strings.Join(keys, ", ")
		}
	case ToolSetSettings:
		set, unset, all, err := settingsChange(p.args)
		if err != nil {
			p.Err = err
			return p
		}
		p.Title = describeChange(set, unset, all)
		p.Preview = previewChange(set, unset, all)
		p.Ask = true
	}
	return p
}

// settingsChange reads and checks a set_settings call's arguments, so a
// bad key or value goes back to the model before anyone is asked.
func settingsChange(args map[string]any) (set map[string]string, unset []string, all bool, err error) {
	switch scope, _ := args["scope"].(string); strings.ToLower(strings.TrimSpace(scope)) {
	case "", "model", "this model":
	case "all", "all models", "global":
		all = true
	default:
		return nil, nil, false, fmt.Errorf("scope is %q; use model or all", scope)
	}
	set = map[string]string{}
	if raw, ok := args["set"].(map[string]any); ok {
		for k, v := range raw {
			def, ok := settings.Lookup(k)
			if !ok {
				return nil, nil, false, settings.UnknownError(k)
			}
			if def.LocalOnly {
				return nil, nil, false, fmt.Errorf("%s can only be set by the user, with alpaca config on the server", def.Key)
			}
			text := scalarText(v)
			norm, err := def.Normalize(text)
			if err != nil {
				return nil, nil, false, fmt.Errorf("%s: %v", def.Key, err)
			}
			set[def.Key] = norm
		}
	} else if args["set"] != nil {
		return nil, nil, false, fmt.Errorf(`set must be an object of key to value, like {"temperature": "0.7"}`)
	}
	for _, k := range stringList(args["unset"]) {
		def, ok := settings.Lookup(k)
		if !ok {
			return nil, nil, false, settings.UnknownError(k)
		}
		if def.LocalOnly {
			return nil, nil, false, fmt.Errorf("%s can only be changed by the user", def.Key)
		}
		unset = append(unset, def.Key)
	}
	if len(set) == 0 && len(unset) == 0 {
		return nil, nil, false, fmt.Errorf("nothing to change: pass set, unset or both")
	}
	return set, unset, all, nil
}

func scalarText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "on"
		}
		return "off"
	case nil:
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func stringList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		out = append(out, strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ' ' })...)
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func scopeLabel(all bool) string {
	if all {
		return "all models"
	}
	return "this model"
}

// describeChange is the transcript title: "set temperature 0.7, ctx-size 16384".
func describeChange(set map[string]string, unset []string, all bool) string {
	var parts []string
	for _, k := range sortedKeys(set) {
		parts = append(parts, k+" "+set[k])
	}
	for _, k := range unset {
		parts = append(parts, "clear "+k)
	}
	title := "settings: " + strings.Join(parts, ", ")
	if all {
		title += " (all models)"
	}
	return title
}

// previewChange is what the approval prompt shows, one setting a line.
func previewChange(set map[string]string, unset []string, all bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "for %s\n", scopeLabel(all))
	for _, k := range sortedKeys(set) {
		fmt.Fprintf(&b, "+ %s = %s\n", k, set[k])
	}
	for _, k := range unset {
		fmt.Fprintf(&b, "- %s\n", k)
	}
	return strings.TrimRight(b.String(), "\n")
}

// RunSettings carries out a planned settings call.
func RunSettings(ctx context.Context, p Plan, access SettingsAccess) Result {
	if p.Err != nil {
		return Result{Output: "Error: " + p.Err.Error(), Summary: p.Err.Error(), Failed: true}
	}
	if access == nil {
		return Result{Output: "Error: not connected to a server", Summary: "not connected", Failed: true}
	}
	switch p.Name() {
	case ToolGetSettings:
		view, err := access.Settings(ctx)
		if err != nil {
			return Result{Output: "Error: " + err.Error(), Summary: err.Error(), Failed: true}
		}
		out, n := formatSettings(view, stringList(p.args["keys"]))
		return Result{Output: out, Summary: fmt.Sprintf("%d settings", n)}
	case ToolSetSettings:
		set, unset, all, err := settingsChange(p.args)
		if err != nil {
			return Result{Output: "Error: " + err.Error(), Summary: err.Error(), Failed: true}
		}
		view, err := access.UpdateSettings(ctx, all, set, unset)
		if err != nil {
			return Result{Output: "Error: " + err.Error(), Summary: err.Error(), Failed: true}
		}
		keys := append(sortedKeys(set), unset...)
		out, _ := formatSettings(view, keys)
		restart := false
		for _, k := range keys {
			if e, ok := view.Lookup(k); ok && e.Scope == settings.Load {
				restart = true
			}
		}
		note := "Saved for " + scopeLabel(all) + ". Sampling settings apply from the next reply."
		if restart {
			note = "Saved for " + scopeLabel(all) + ". The model restarts with them on the next message."
		}
		return Result{
			Output:  note + "\n" + out,
			Summary: "saved",
			Detail:  previewChange(set, unset, all),
		}
	}
	return Result{Output: "Error: not a settings tool", Summary: "not a settings tool", Failed: true}
}

// formatSettings lists settings for the model: one line each, with the
// value, where it came from, and what the setting takes.
func formatSettings(view settings.View, keys []string) (string, int) {
	want := map[string]bool{}
	for _, k := range keys {
		if def, ok := settings.Lookup(k); ok {
			want[def.Key] = true
		} else {
			want[k] = true
		}
	}
	var b strings.Builder
	if view.Model != "" {
		fmt.Fprintf(&b, "Settings for %s (key = value [source]: what it is; accepts):\n", view.Model)
	}
	n := 0
	group := ""
	for _, e := range view.Entries {
		if len(want) > 0 && !want[e.Key] {
			continue
		}
		if e.Group != group {
			group = e.Group
			fmt.Fprintf(&b, "\n%s\n", settings.GroupTitle(group))
		}
		value := e.Value
		if value == "" {
			value = "unset (default: " + e.Default + ")"
		}
		accepts := string(e.Kind)
		if len(e.Choices) > 0 {
			accepts = strings.Join(e.Choices, "|")
		}
		ro := ""
		if e.LocalOnly {
			ro = " (only the user can change this)"
		}
		fmt.Fprintf(&b, "%s = %s [%s]: %s; %s%s\n", e.Key, value, e.Source, firstSentence(e.Help), accepts, ro)
		n++
	}
	if n == 0 {
		return "No settings matched " + strings.Join(keys, ", ") + ".", 0
	}
	return strings.TrimRight(b.String(), "\n"), n
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i]
	}
	return strings.TrimSuffix(s, ".")
}

// Refuse is a call that cannot run, planned only to send err back.
func Refuse(call client.ToolCall, err error) Plan {
	return Plan{call: call, Title: Describe(call), Err: err}
}
