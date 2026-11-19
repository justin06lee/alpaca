package config

import "testing"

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
