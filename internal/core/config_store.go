package core

import "database/sql"

// ConfigGet returns a config value or default.
func ConfigGet(key, def string) string {
	var value string
	err := DB().QueryRow("SELECT value FROM configs WHERE key = ?", key).Scan(&value)
	if err == sql.ErrNoRows || err != nil {
		return def
	}
	return value
}

// ConfigSet upserts a config value.
func ConfigSet(key, value string) error {
	_, err := DB().Exec("INSERT INTO configs(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// ConfigGetAll returns all config rows.
func ConfigGetAll() map[string]string {
	out := map[string]string{}
	rows, err := DB().Query("SELECT key, value FROM configs")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			out[k] = v
		}
	}
	return out
}

// ConfigSetMany writes several values in one transaction.
func ConfigSetMany(data map[string]string) error {
	tx, err := DB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range data {
		if _, err := tx.Exec("INSERT INTO configs(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}
