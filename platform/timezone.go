package main

import (
	"database/sql"
	"fmt"
	"time"
	_ "time/tzdata"
)

const defaultOrganizationTimezone = "Asia/Shanghai"

func loadOrganizationTimezone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("organization timezone must be an explicit IANA name, not Local")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid organization timezone %q", name)
	}
	return loc, nil
}

// 月份是已落库的归集事实，不能因重启时机器时区或配置变化而混用口径。
func organizationLocation(db *sql.DB, requested string) (*time.Location, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var saved string
	err = tx.QueryRow("SELECT timezone FROM organization_settings WHERE id=1").Scan(&saved)
	if err == sql.ErrNoRows {
		var hasHistory bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM attempts) OR EXISTS(SELECT 1 FROM call_events) OR EXISTS(SELECT 1 FROM cursors)").Scan(&hasHistory); err != nil {
			return nil, err
		}
		if hasHistory {
			return nil, fmt.Errorf("organization timezone is missing while usage history exists; restore matching settings")
		}
		saved = requested
		if saved == "" {
			saved = defaultOrganizationTimezone
		}
		if _, err = loadOrganizationTimezone(saved); err != nil {
			return nil, err
		}
		if _, err = tx.Exec("INSERT INTO organization_settings(id,timezone) VALUES(1,?)", saved); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	loc, err := loadOrganizationTimezone(saved)
	if err != nil {
		return nil, fmt.Errorf("persisted organization timezone is invalid: %w", err)
	}
	if requested != "" && requested != saved {
		return nil, fmt.Errorf("organization timezone is fixed to %q in this database; changing it requires an explicit data migration", saved)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return loc, nil
}
