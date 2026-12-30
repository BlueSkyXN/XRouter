package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func timezoneSettings(t *testing.T, zone string) Settings {
	t.Helper()
	return Settings{DBPath: filepath.Join(t.TempDir(), "platform.db"), CoreURL: "http://core.test", AdminURL: "http://core.test", PublicURL: "http://platform.test",
		AdminKey: "fixture-admin", DataKey: "fixture-data", SigningKey: strings.Repeat("s", 32), AdminUser: "admin", AdminPassword: "test-password-long", Timezone: zone}
}

func TestOrganizationTimezonePersistsAcrossRestart(t *testing.T) {
	for _, zone := range []string{"", "UTC", "America/New_York"} {
		t.Run(zone, func(t *testing.T) {
			cfg := timezoneSettings(t, zone)
			s, err := NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			want := zone
			if want == "" {
				want = "Asia/Shanghai"
			}
			if s.location.String() != want || s.cfg.Timezone != want {
				t.Fatal("wrong initial timezone")
			}
			s.Close()
			cfg.Timezone = ""
			s, err = NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if s.location.String() != want {
				t.Fatal("restart default replaced saved timezone")
			}
			cfg.Timezone = "Pacific/Honolulu"
			if other, err := NewServer(cfg); err == nil {
				other.Close()
				t.Fatal("changed timezone silently mixed accounting periods")
			}
			var saved string
			if err := s.db.QueryRow("SELECT timezone FROM organization_settings WHERE id=1").Scan(&saved); err != nil || saved != want {
				t.Fatal("failed startup changed organization timezone", err)
			}
		})
	}
}

func TestOrganizationTimezoneRejectsInvalidConfigurationAndStorage(t *testing.T) {
	for _, zone := range []string{"Local", "not/a-timezone", " ", "../zone"} {
		cfg := timezoneSettings(t, zone)
		if s, err := NewServer(cfg); err == nil {
			s.Close()
			t.Fatal("invalid timezone accepted", zone)
		}
		if _, err := os.Stat(cfg.DBPath); !os.IsNotExist(err) {
			t.Fatal("invalid configuration created a database")
		}
	}
	cfg := timezoneSettings(t, "UTC")
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE organization_settings SET timezone='Local'"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	cfg.Timezone = ""
	if s, err := NewServer(cfg); err == nil {
		s.Close()
		t.Fatal("invalid saved timezone silently fell back")
	}
}

func TestTimezoneMigrationPreservesLegacyPeriods(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v5.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migration, migration2, migration3, migration4, migration5,
		`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('p','a','app','svc','request','completed',8,'known','2026-09-30T16:00:00Z','2026-10','{}')`} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := organizationLocation(db, "UTC"); err == nil {
		t.Fatal("legacy accounting accepted another timezone")
	}
	loc, err := organizationLocation(db, "")
	if err != nil || loc.String() != "Asia/Shanghai" {
		t.Fatal("legacy timezone not retained", err)
	}
	var period, record string
	var total int
	if err := db.QueryRow("SELECT period,record,total_tokens FROM attempts").Scan(&period, &record, &total); err != nil || period != "2026-10" || record != "{}" || total != 8 {
		t.Fatal("timezone migration rewrote usage", err)
	}
	if _, err := db.Exec("DELETE FROM organization_settings"); err != nil {
		t.Fatal(err)
	}
	if _, err := organizationLocation(db, ""); err == nil {
		t.Fatal("missing saved settings silently reset accounting basis")
	}
}

func TestTimezoneCollectionUsesSavedDSTRulesAndStartMonth(t *testing.T) {
	core := &collectorCore{records: []map[string]any{
		collectorRecord(1, "winter", "started"), collectorRecord(2, "winter", "completed"),
		collectorRecord(3, "summer", "started"), collectorRecord(4, "summer", "completed"),
	}}
	core.records[0]["timestamp"], core.records[1]["timestamp"] = "2026-02-01T04:30:00Z", "2026-02-01T05:30:00Z"
	core.records[2]["timestamp"], core.records[3]["timestamp"] = "2026-07-01T04:30:00Z", "2026-07-01T04:31:00Z"
	up := httptest.NewServer(core)
	defer up.Close()
	cfg := timezoneSettings(t, "America/New_York")
	cfg.CoreURL, cfg.AdminURL = up.URL, up.URL
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	seedApplication(t, s)
	s.Close()
	cfg.Timezone = ""
	s, err = NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	cookie := adminLogin(t, s)
	for _, month := range []string{"2026-01", "2026-07"} {
		w := request(t, s, "GET", "/api/usage?month="+month, nil, cookie)
		var response map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["timezone"] != "America/New_York" {
			t.Fatal("API did not expose saved organization timezone", w.Code)
		}
		v := readUsage(t, s, cookie, "?month="+month)
		if v.Summary[0].Attempts != 1 || v.Summary[0].Known != 8 {
			t.Fatal("incorrect month across DST or late terminal event", month, v)
		}
	}
	if v := readUsage(t, s, cookie, "?month=2026-02"); v.Summary[0].Attempts != 0 {
		t.Fatal("late terminal moved winter attempt into next month", v)
	}
}
