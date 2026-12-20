package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/zenkiet/bundle-pilot/internal/pkg/asset"
)

func TestSnapshotServesOnlyTheDefaultsBase(t *testing.T) {
	inv := Inventory{
		Bundles: []*Bundle{
			{Version: "3.23.0", base: "/", files: map[string]*asset.Asset{"/app.js": asset.New("/app.js", []byte("a"), nil)}},
			{Version: "4.0.0", base: "/client/", files: map[string]*asset.Asset{"/only-new.js": asset.New("/only-new.js", []byte("b"), nil)}},
		},
		Config: Config{Default: "3.23.0", Rules: []Rule{{ID: "big-bang", Bundle: "4.0.0"}}},
	}
	s := NewSnapshot(inv, time.Now(), "")
	if s.BasePath != "/" || s.Bundle("3.23.0") == nil {
		t.Fatalf("base %q, 3.23.0 served %v", s.BasePath, s.Bundle("3.23.0") != nil)
	}
	if s.Bundle("4.0.0") != nil || s.Config.Rules[0].Active {
		t.Fatal("4.0.0, built for /client/, is served or a rule routes to it")
	}
	if a, _ := s.Lookup(s.Default, "/only-new.js"); a != nil {
		t.Fatal("base-mismatched bundle leaked into fallback")
	}
	var texts []string
	for _, issue := range s.Issues {
		texts = append(texts, issue.Text)
	}
	issues := strings.Join(texts, "\n")
	for _, want := range []string{"bundle 4.0.0 has <base href> /client/, the gateway serves /", "rule big-bang: bundle 4.0.0 has another <base href>"} {
		if !strings.Contains(issues, want) {
			t.Errorf("issues lack %q:\n%s", want, issues)
		}
	}

	inv.Bundles[0].base = "/client/"
	if s := NewSnapshot(inv, time.Now(), ""); s.Bundle("4.0.0") == nil || !s.Config.Rules[0].Active {
		t.Fatal("bundles on one base: 4.0.0 is not served")
	}
}

func TestRefreshRenewsAnExpiredSessionFor30Days(t *testing.T) {
	a := Auth{Username: "admin", Hash: "h"}
	login := time.Now().Add(-29 * 24 * time.Hour)
	token, _ := a.Session(login)
	if _, ok := a.SessionExpiry(token); ok {
		t.Fatal("a 29-day-old token still authorizes calls")
	}
	fresh, exp, err := a.Refresh(token, time.Now())
	if err != nil {
		t.Fatalf("Refresh of an expired token inside 30 days: %v", err)
	}
	if _, ok := a.SessionExpiry(fresh); !ok || exp.After(login.Add(sessionMax)) {
		t.Errorf("fresh token expires %v (valid %v), want it valid and no later than 30 days after the login", exp, ok)
	}
	if _, _, err := a.Refresh(token, login.Add(sessionMax)); err == nil {
		t.Error("Refresh 30 days after the login succeeded")
	}
	if _, _, err := (Auth{Username: "admin", Hash: "changed"}).Refresh(token, time.Now()); err == nil {
		t.Error("Refresh after a password change succeeded")
	}
	if _, _, err := (Auth{Username: "other", Hash: "h"}).Refresh(token, time.Now()); err == nil {
		t.Error("Refresh after a username change succeeded")
	}
	if _, ok := a.SessionExpiry(fresh[:len(fresh)-1] + "X"); ok {
		t.Error("tampered token accepted")
	}
}

func TestAllowsRejectsUnknownScopes(t *testing.T) {
	if Allows("", "") || Allows("bad", "bad") || Allows("admin", "bad") || Allows("bad", "read") {
		t.Fatal("unknown scope allowed")
	}
	if !Allows("admin", "read") || !Allows("upload", "upload") || Allows("read", "upload") {
		t.Fatal("valid scope ordering broken")
	}
}

func TestDecideWithNoBundlesErrors(t *testing.T) {
	s := NewSnapshot(Inventory{}, time.Now(), "")
	if _, _, err := s.Decide(Facts{"user": "u1"}, time.Now()); err == nil {
		t.Fatal("expected error when no bundles exist")
	}
}

func TestRuleShadowedNamesFirstRule(t *testing.T) {
	inv := Inventory{
		Bundles: []*Bundle{{Version: "1.0.0", base: "/"}},
		Config: Config{
			Default: "1.0.0",
			Rules: []Rule{
				{ID: "r1", Bundle: "1.0.0", key: `{"user":"a"}`},
				{ID: "r2", Bundle: "1.0.0", key: `{"user":"a"}`},
				{ID: "r3", Bundle: "1.0.0", key: `{"user":"a"}`},
			},
		},
	}
	s := NewSnapshot(inv, time.Now(), "")
	for _, issue := range s.Issues {
		if issue.Rule == "r3" && !strings.Contains(issue.Text, "rule r1") {
			t.Fatalf("got %q, want shadowed by rule r1", issue.Text)
		}
	}
}
