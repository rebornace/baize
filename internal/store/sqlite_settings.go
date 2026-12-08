package store

import "database/sql"

// settingsKey returns the settings key column name, quoted for MySQL where
// KEY is a reserved word.
func (s *SQLStore) settingsKey() string {
	if s.dialect == DialectMySQL {
		return "`key`"
	}
	return "key"
}

func (s *SQLStore) GetSetting(key string) ([]byte, bool, error) {
	var value sql.NullString
	err := s.queryRow(`SELECT value_json FROM settings WHERE `+s.settingsKey()+` = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !value.Valid || value.String == "" {
		return nil, false, nil
	}
	return []byte(value.String), true, nil
}

func (s *SQLStore) UpsertSetting(key string, jsonRaw []byte) error {
	_, err := s.exec(
		`INSERT INTO settings (`+s.settingsKey()+`, value_json) VALUES (?, ?)
		 ON CONFLICT(`+s.settingsKey()+`) DO UPDATE SET value_json = excluded.value_json`,
		key, string(jsonRaw),
	)
	return err
}

func (s *SQLStore) ListSettingsByPrefix(prefix string) (map[string][]byte, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if s.dialect == DialectMySQL {
		k := s.settingsKey()
		rows, err = s.query(
			`SELECT `+k+`, value_json FROM settings WHERE LEFT(`+k+`, CHAR_LENGTH(?)) = ?`,
			prefix, prefix,
		)
	} else {
		rows, err = s.query(
			`SELECT key, value_json FROM settings WHERE substr(key, 1, length(?)) = ?`,
			prefix, prefix,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var (
			key   string
			value sql.NullString
		)
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if !value.Valid || value.String == "" {
			continue
		}
		out[key] = []byte(value.String)
	}
	return out, rows.Err()
}
