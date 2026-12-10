package config

import (
	"os"
	"testing"
)

// writeServerFile plants a server.json in a throwaway config directory.
func writeServerFile(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	path, err := Path(serverFile)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", serverFile, err)
	}
	return path
}

func TestLoadServerMintsOnceThenReuses(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	first, fresh, err := LoadServer()
	if err != nil {
		t.Fatalf("first LoadServer: %v", err)
	}
	if !fresh {
		t.Error("first run was not reported as fresh")
	}
	if first.ID == "" || first.APIKey == "" || first.Name == "" {
		t.Fatalf("first run left the identity incomplete: %+v", first)
	}

	// Connect strings already in circulation carry this id and key, so a
	// restart must hand back the same ones.
	second, fresh, err := LoadServer()
	if err != nil {
		t.Fatalf("second LoadServer: %v", err)
	}
	if fresh {
		t.Error("a restart was reported as a first run")
	}
	if *second != *first {
		t.Errorf("identity changed across restarts: %+v -> %+v", first, second)
	}
}

// A file that lost one required field used to be replaced wholesale, throwing
// away whichever half of the identity was still there along with the name and
// model. Only the missing piece may be minted.
func TestLoadServerKeepsWhatAPartialFileStillHas(t *testing.T) {
	cases := []struct {
		name string
		body string
		want Server // empty fields are the ones expected to be minted
	}{
		{
			name: "only api key and model",
			body: `{"api_key": "alp_kept", "model": "llama3.2:latest"}`,
			want: Server{APIKey: "alp_kept", Model: "llama3.2:latest"},
		},
		{
			name: "only id",
			body: `{"id": "a1b2c3d4e5f6"}`,
			want: Server{ID: "a1b2c3d4e5f6"},
		},
		{
			name: "key lost, everything else kept",
			body: `{"id": "a1b2c3d4e5f6", "name": "workshop", "model": "qwen3:8b"}`,
			want: Server{ID: "a1b2c3d4e5f6", Name: "workshop", Model: "qwen3:8b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeServerFile(t, tc.body)

			srv, fresh, err := LoadServer()
			if err != nil {
				t.Fatalf("LoadServer: %v", err)
			}
			if !fresh {
				t.Error("minting part of the identity was not reported as fresh")
			}
			if srv.ID == "" || srv.APIKey == "" || srv.Name == "" {
				t.Fatalf("identity left incomplete: %+v", srv)
			}
			if tc.want.ID != "" && srv.ID != tc.want.ID {
				t.Errorf("ID = %q, want the persisted %q kept", srv.ID, tc.want.ID)
			}
			if tc.want.APIKey != "" && srv.APIKey != tc.want.APIKey {
				t.Errorf("APIKey = %q, want the persisted %q kept", srv.APIKey, tc.want.APIKey)
			}
			if tc.want.Name != "" && srv.Name != tc.want.Name {
				t.Errorf("Name = %q, want the persisted %q kept", srv.Name, tc.want.Name)
			}
			if srv.Model != tc.want.Model {
				t.Errorf("Model = %q, want the persisted %q kept", srv.Model, tc.want.Model)
			}

			// The healed identity must have been saved, or the minted half
			// would change again on every launch.
			again, fresh, err := LoadServer()
			if err != nil {
				t.Fatalf("reload: %v", err)
			}
			if fresh {
				t.Error("the healed identity was not persisted")
			}
			if *again != *srv {
				t.Errorf("identity changed on reload: %+v -> %+v", srv, again)
			}
		})
	}
}

// Self-healing stops at a file that does not parse: guessing there could
// replace a key the user can still recover by fixing a stray comma.
func TestLoadServerRefusesACorruptFile(t *testing.T) {
	const body = `{"id": "a1b2c3d4e5f6", "api_key": "alp_kept",`
	path := writeServerFile(t, body)

	if _, _, err := LoadServer(); err == nil {
		t.Fatal("LoadServer accepted a file that does not parse")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(after) != body {
		t.Errorf("a corrupt %s was overwritten", serverFile)
	}
}
