package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/settings"
)

func settingsCall(name string, args any) client.ToolCall {
	raw, _ := json.Marshal(args)
	var c client.ToolCall
	c.ID = "call_1"
	c.Function.Name = name
	c.Function.Arguments = string(raw)
	return c
}

// Without the user's allowance on the message, a settings call never runs,
// however the model came to make it.
func TestSettingsCallsNeedTheMessagesAllowance(t *testing.T) {
	for _, name := range []string{ToolGetSettings, ToolSetSettings} {
		p := PlanSettings(settingsCall(name, map[string]any{"set": map[string]any{"temperature": "0.7"}}), false)
		if p.Err == nil || !strings.Contains(p.Err.Error(), "not allowed") {
			t.Errorf("%s planned without the allowance: %+v", name, p)
		}
		r := RunSettings(context.Background(), p, &fakeSettings{})
		if !r.Failed {
			t.Errorf("%s ran without the allowance", name)
		}
	}
}

func TestSetSettingsIsCheckedAndAsksFirst(t *testing.T) {
	p := PlanSettings(settingsCall(ToolSetSettings, map[string]any{
		"set":   map[string]any{"temp": 0.7, "ctx": "16384", "flash-attn": "ON"},
		"unset": []string{"top-k"},
	}), true)
	if p.Err != nil {
		t.Fatal(p.Err)
	}
	if !p.Ask {
		t.Error("a settings change must wait for a yes unless the mode says otherwise")
	}
	for _, want := range []string{"+ temperature = 0.7", "+ ctx-size = 16384", "+ flash-attn = on", "- top-k", "for this model"} {
		if !strings.Contains(p.Preview, want) {
			t.Errorf("preview lacks %q:\n%s", want, p.Preview)
		}
	}
	if !Ask.Asks(p) || !AutoEdit.Asks(p) || Yolo.Asks(p) {
		t.Error("ask and auto edits ask before a settings change; yolo does not")
	}

	for name, args := range map[string]map[string]any{
		"unknown key":     {"set": map[string]any{"temprature-ish": "1"}},
		"bad value":       {"set": map[string]any{"temperature": "hot"}},
		"user-only key":   {"set": map[string]any{"extra-args": "--tools all"}},
		"nothing":         {},
		"bad scope":       {"set": map[string]any{"temperature": "1"}, "scope": "everywhere"},
		"set not an obj":  {"set": "temperature=1"},
		"unset user-only": {"unset": []string{"extra-args"}},
	} {
		if p := PlanSettings(settingsCall(ToolSetSettings, args), true); p.Err == nil {
			t.Errorf("%s: planned without an error", name)
		}
	}
}

type fakeSettings struct {
	all   bool
	set   map[string]string
	unset []string
}

func (f *fakeSettings) Settings(context.Context) (settings.View, error) {
	return view(f.set), nil
}

func (f *fakeSettings) UpdateSettings(_ context.Context, all bool, set map[string]string, unset []string) (settings.View, error) {
	f.all, f.set, f.unset = all, set, unset
	return view(set), nil
}

func view(set map[string]string) settings.View {
	v := settings.View{Model: "qwen", Groups: settings.Groups}
	for _, d := range settings.Defs {
		e := settings.Entry{Key: d.Key, Group: d.Group, Kind: d.Kind, Scope: d.Scope, Help: d.Help, Default: d.Default, Source: settings.FromDefault}
		if val, ok := set[d.Key]; ok {
			e.Value, e.Source = val, settings.FromModel
		}
		v.Entries = append(v.Entries, e)
	}
	return v
}

func TestRunSettingsChangesAndReads(t *testing.T) {
	f := &fakeSettings{}
	p := PlanSettings(settingsCall(ToolSetSettings, map[string]any{
		"set": map[string]any{"ctx-size": "32768"}, "scope": "all",
	}), true)
	r := RunSettings(context.Background(), p, f)
	if r.Failed {
		t.Fatal(r.Output)
	}
	if !f.all || f.set["ctx-size"] != "32768" {
		t.Errorf("update = all %v, set %v", f.all, f.set)
	}
	if !strings.Contains(r.Output, "restarts") || !strings.Contains(r.Output, "ctx-size = 32768 [this model]") {
		t.Errorf("output does not report the change:\n%s", r.Output)
	}

	p = PlanSettings(settingsCall(ToolGetSettings, map[string]any{"keys": []string{"temperature", "top-k"}}), true)
	r = RunSettings(context.Background(), p, f)
	if r.Failed || !strings.Contains(r.Output, "temperature = unset") || !strings.Contains(r.Output, "top-k") ||
		strings.Contains(r.Output, "ctx-size") {
		t.Errorf("get_settings output:\n%s", r.Output)
	}
}
