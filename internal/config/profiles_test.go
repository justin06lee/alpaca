package config

import (
	"os"
	"testing"
)

// writeProfilesFile plants a hand-written profiles.json in a throwaway config
// directory, the way a user editing the file would leave it.
func writeProfilesFile(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	path, err := Path(profilesFile)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", profilesFile, err)
	}
	return path
}

// `"name": null` is an easy slip when deleting a profile by hand. It used to
// leave a nil pointer in the store that ByID dereferenced.
func TestLoadProfilesDropsNullEntries(t *testing.T) {
	writeProfilesFile(t, `{
		"default": "box",
		"profiles": {
			"box":   {"id": "abc", "name": "box", "api_key": "k"},
			"ghost": null
		}
	}`)

	profiles, err := LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	if _, ok := profiles.Entries["ghost"]; ok {
		t.Error("the null entry survived loading")
	}
	if got := profiles.Names(); len(got) != 1 || got[0] != "box" {
		t.Errorf("Names() = %v, want only box", got)
	}
	// Each of these walked the nil entry and panicked.
	if _, ok := profiles.ByID("nope"); ok {
		t.Error("ByID matched an id nothing has")
	}
	if prof, ok := profiles.ByID("abc"); !ok || prof.Name != "box" {
		t.Errorf("ByID(abc) = %v, %v", prof, ok)
	}
	if _, ok := profiles.LocalEntry(); ok {
		t.Error("LocalEntry found a local profile where there is none")
	}
}

// Every lookup goes by map key, so the key wins over a "name" field that
// disagrees with it — or is missing altogether.
func TestLoadProfilesNamesEntriesAfterTheirKey(t *testing.T) {
	writeProfilesFile(t, `{
		"default": "box",
		"profiles": {
			"box":    {"id": "abc", "name": "renamed-by-hand", "api_key": "k"},
			"laptop": {"id": "def", "api_key": "k"}
		}
	}`)

	profiles, err := LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	for _, key := range []string{"box", "laptop"} {
		prof, ok := profiles.Entries[key]
		if !ok {
			t.Fatalf("entry %q went missing", key)
		}
		if prof.Name != key {
			t.Errorf("Entries[%q].Name = %q, want the key — lookups by Name would miss", key, prof.Name)
		}
	}
}

func TestLoadProfilesRepairsDanglingDefault(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "default names a missing profile",
			body: `{"default": "gone", "profiles": {"b": {"id": "2"}, "a": {"id": "1"}}}`,
			want: "a",
		},
		{
			name: "default names a null entry",
			body: `{"default": "ghost", "profiles": {"ghost": null, "box": {"id": "1"}}}`,
			want: "box",
		},
		{
			name: "no default recorded",
			body: `{"profiles": {"b": {"id": "2"}, "a": {"id": "1"}}}`,
			want: "a",
		},
		{
			name: "valid default is left alone",
			body: `{"default": "b", "profiles": {"b": {"id": "2"}, "a": {"id": "1"}}}`,
			want: "b",
		},
		{
			name: "nothing to point at",
			body: `{"default": "gone", "profiles": {}}`,
			want: "gone",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeProfilesFile(t, tc.body)

			profiles, err := LoadProfiles()
			if err != nil {
				t.Fatalf("LoadProfiles: %v", err)
			}
			if profiles.Default != tc.want {
				t.Errorf("Default = %q, want %q", profiles.Default, tc.want)
			}
			if len(profiles.Entries) > 0 {
				if _, err := profiles.Get(""); err != nil {
					t.Errorf("Get(\"\") = %v, want the repaired default to resolve", err)
				}
			}

			// A load must stay a read: the repair reaches disk with the next
			// ordinary save, not behind the user's back.
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if string(after) != tc.body {
				t.Errorf("LoadProfiles rewrote %s", profilesFile)
			}
		})
	}
}

func TestLocalEntryRoundTrips(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	_, err := UpdateProfiles(func(p *Profiles) error {
		p.Add(&Profile{ID: "abc", Name: "box", APIKey: "k"})
		p.Add(&Profile{ID: "local", Name: "local", Local: true, Model: "llama3.2:latest"})
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateProfiles: %v", err)
	}

	loaded, err := LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	prof, ok := loaded.LocalEntry()
	if !ok {
		t.Fatal("LocalEntry missed the profile that was just saved")
	}
	if prof.Name != "local" || prof.Model != "llama3.2:latest" || !prof.Local {
		t.Errorf("local profile = %+v", prof)
	}
	if loaded.Default != "box" {
		t.Errorf("default = %q, adding a local profile must not steal an existing default", loaded.Default)
	}
}
