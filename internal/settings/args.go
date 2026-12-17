package settings

import (
	"fmt"
	"strconv"
	"strings"
)

// LoadArgs turns the load settings into llama-server flags. Settings the
// engine applies itself (context size, draft model, keep-alive, extra args)
// are left out; so is anything unset, which leaves llama.cpp's own default.
func LoadArgs(vals []Value) []string {
	var args []string
	for _, v := range vals {
		d := v.Def
		if d.Scope != Load || d.Engine || !v.Set() {
			continue
		}
		if d.Kind == Bool {
			switch {
			case v.Value == "on":
				args = append(args, d.Flag)
			case d.Off != "":
				args = append(args, d.Off)
			}
			continue
		}
		args = append(args, d.Flag, v.Value)
	}
	return args
}

// RequestParams turns the request settings into llama-server request
// fields, typed as it expects them.
func RequestParams(vals []Value) map[string]any {
	out := map[string]any{}
	for _, v := range vals {
		d := v.Def
		if d.Scope != Request || !v.Set() {
			continue
		}
		switch {
		case d.Key == "samplers":
			out[d.Param] = strings.Split(v.Value, ";")
		case d.Kind == Int, d.Key == "mirostat":
			n, err := strconv.ParseInt(v.Value, 10, 64)
			if err == nil {
				out[d.Param] = n
			}
		case d.Kind == Float:
			f, err := strconv.ParseFloat(v.Value, 64)
			if err == nil {
				out[d.Param] = f
			}
		case d.Kind == Bool:
			out[d.Param] = v.Value == "on"
		default:
			out[d.Param] = v.Value
		}
	}
	return out
}

// refused are llama-server flags extra-args may not use. alpaca runs every
// model on loopback behind a key of its own, with no web page, no tools and
// no network access; each of these would undo one of those, or point the
// server at a different model than the one asked for.
var refused = map[string]string{}

func init() {
	for reason, flags := range map[string][]string{
		"alpaca sets where the engine listens": {
			"--host", "--port", "--reuse-port", "--api-prefix", "--path",
		},
		"alpaca sets the engine's key": {
			"--api-key", "--api-key-file", "--ssl-key-file", "--ssl-cert-file",
		},
		"alpaca keeps the engine's tools, agent and web page off": {
			"--tools", "--tools-runtime", "--allow-unauthenticated-tools", "--mcp-servers-config",
			"--mcp-servers-json", "-ag", "--agent", "--ui", "--webui", "--ui-agent", "--ui-config",
			"--webui-config", "--ui-config-file", "--webui-config-file", "--ui-mcp-proxy",
			"--webui-mcp-proxy", "--ui-mcp-proxy-allow-private-urls", "--props", "--connect",
			"--connect-code", "--media-allow-private-urls",
		},
		"alpaca picks the model; install others with alpaca install": {
			"-m", "--model", "-mu", "--model-url", "-dr", "--docker-repo", "-hf", "-hfr", "--hf-repo",
			"-hff", "--hf-file", "-hft", "--hf-token", "--models-dir", "--models-preset", "-a", "--alias",
			"-mmu", "--mmproj-url", "--spec-draft-hf", "-hfd", "-hfrd", "--hf-repo-draft",
			"--embd-gemma-default", "--fim-qwen-1.5b-default", "--fim-qwen-3b-default",
			"--fim-qwen-7b-default", "--fim-qwen-7b-spec", "--fim-qwen-14b-spec",
			"--fim-qwen-30b-default", "--gpt-oss-20b-default", "--gpt-oss-120b-default",
			"--vision-gemma-4b-default", "--vision-gemma-12b-default", "--spec-default",
		},
		"alpaca reads the engine's log; it must stay on stderr": {
			"--log-disable", "--log-file", "--log-prompts-dir", "--log-jsonl",
		},
		"it writes files outside alpaca's control": {
			"--slot-save-path", "--media-path",
		},
	} {
		for _, f := range flags {
			refused[f] = reason
		}
	}
}

// ExtraArgs splits the extra-args setting into arguments, honouring single
// and double quotes, and refuses flags alpaca must control itself.
func ExtraArgs(s string) ([]string, error) {
	args, err := splitArgs(s)
	if err != nil {
		return nil, err
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		if reason, ok := refused[name]; ok {
			return nil, fmt.Errorf("extra-args cannot use %s: %s", name, reason)
		}
	}
	return args, nil
}

func splitArgs(s string) ([]string, error) {
	var (
		args  []string
		cur   strings.Builder
		quote rune
		have  bool
	)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, have = r, true
		case r == ' ' || r == '\t':
			if have {
				args = append(args, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("extra-args has an unclosed %c quote", quote)
	}
	if have {
		args = append(args, cur.String())
	}
	return args, nil
}
