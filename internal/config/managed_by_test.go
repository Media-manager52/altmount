package config

import (
	"encoding/json"
	"testing"
)

func TestValidateManagedBy(t *testing.T) {
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"", true},
		{ManagedByMediaManager, true},
		{"someone-else", false},
	} {
		cfg := DefaultConfig()
		cfg.ManagedBy = tc.value
		err := cfg.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("managed_by %q: err = %v, want ok = %v", tc.value, err, tc.ok)
		}
	}
}

func TestManagedBySurvivesCopyAndJSON(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ManagedBy = ManagedByMediaManager
	if got := cfg.DeepCopy().ManagedBy; got != ManagedByMediaManager {
		t.Fatalf("DeepCopy dropped managed_by: %q", got)
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		ManagedBy string `json:"managed_by"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ManagedBy != ManagedByMediaManager {
		t.Fatalf("JSON managed_by = %q", decoded.ManagedBy)
	}
}
