package synapseimport

import (
	"fmt"
	"strings"
)

// Reading the parts of an account that Lattice cannot read either: its own client data, the
// encrypted secrets of its Secure Storage, and its server-side key backup.
//
// Nothing here is decrypted, and nothing here needs to be. The secrets are ciphertext under a
// key the person holds, and the backup's sessions are opaque to a homeserver by design - the
// client checks them. What this step can get wrong is not interpretation but *fidelity*: a
// secret whose MAC was re-encoded, a backup session that lost its id, or a backup version whose
// `auth_data` signature names a master key this server does not hold. Each of those arrives as
// "unlocking failed" on somebody's phone, with a green migration report behind it.

// AccountDataRow is one row of a source's account data: global when RoomID is empty, per room
// otherwise.
type AccountDataRow struct {
	RoomID  string
	Type    string
	Content string
	// StreamID is the source's own ordering. It decides which row wins when a source holds two
	// rows of one type - Lattice keeps one per (user, room, type) - and is never carried over as
	// a position of this server.
	StreamID int64
}

// AccountData reads a source's account data, global and per room, oldest first so that the
// newest row of a type is the one that stays.
func (s *Source) AccountData(mxid string) ([]AccountDataRow, error) {
	var rows []AccountDataRow
	for _, table := range []struct {
		name    string
		columns string
	}{
		{"account_data", "'' as room_id, account_data_type"},
		{"room_account_data", "room_id, account_data_type"},
	} {
		ok, err := s.TableExists(table.name)
		if err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		columns, err := s.Columns(table.name)
		if err != nil {
			return nil, err
		}
		stream := "0"
		if hasString(columns, "stream_id") {
			stream = "coalesce(stream_id, 0)"
		}
		// #nosec G201 G202 -- names come from this file, never from the source database; mxids travel as parameters
		query := fmt.Sprintf(`select %s, content, %s from %s where user_id = ? order by %s asc`,
			table.columns, stream, table.name, stream)
		found, err := s.db.Query(query, mxid)
		if err != nil {
			return nil, fmt.Errorf("reading the %s of %s: %w", table.name, mxid, explainOpen(err))
		}
		for found.Next() {
			var row AccountDataRow
			if err := found.Scan(&row.RoomID, &row.Type, &row.Content, &row.StreamID); err != nil {
				_ = found.Close()
				return nil, fmt.Errorf("reading the %s of %s: %w", table.name, mxid, err)
			}
			rows = append(rows, row)
		}
		if err := found.Err(); err != nil {
			_ = found.Close()
			return nil, fmt.Errorf("reading the %s of %s: %w", table.name, mxid, err)
		}
		_ = found.Close()
	}
	return rows, nil
}

// BackupVersionRow is one version of a source's key backup.
type BackupVersionRow struct {
	// Version is stored as the source wrote it. Lattice numbers backups, and a source whose
	// versions are not numbers is reported rather than renumbered: the number is part of what a
	// client asks for by name.
	Version   string
	Algorithm string
	AuthData  string
	// Deleted is the tombstone a source leaves on a backup the user threw away. Its sessions are
	// usually still in the table; importing either would hand a client a backup it already
	// decided to discard.
	Deleted bool
}

// BackupVersions lists the backup versions of one account, lowest version first.
func (s *Source) BackupVersions(mxid string) ([]BackupVersionRow, error) {
	ok, err := s.TableExists("e2e_room_keys_versions")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("e2e_room_keys_versions")
	if err != nil {
		return nil, err
	}
	deleted := "0"
	if hasString(columns, "deleted") {
		deleted = "coalesce(deleted, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select cast(version as text), coalesce(algorithm, ''),
		coalesce(auth_data, ''), %s from e2e_room_keys_versions where user_id = ?
		order by version asc`, deleted), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the key backup versions of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var versions []BackupVersionRow
	for rows.Next() {
		var version BackupVersionRow
		var wasDeleted int
		if err := rows.Scan(&version.Version, &version.Algorithm, &version.AuthData, &wasDeleted); err != nil {
			return nil, fmt.Errorf("reading the key backup versions of %s: %w", mxid, err)
		}
		version.Deleted = wasDeleted != 0
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

// BackupSessionRow is one stored megolm session of one backup version.
type BackupSessionRow struct {
	Version    string
	RoomID     string
	SessionID  string
	FirstIndex int64
	Forwarded  int64
	Verified   bool
	// Data is the encrypted session as the client wrote it. It is not looked at, and a byte of it
	// that changed makes the session unreadable in a way no report can see.
	Data string
}

// BackupSessions lists the stored sessions of one account, including those under deleted
// versions - which the writing half skips, so that the count of what was left behind is exact.
func (s *Source) BackupSessions(mxid string) ([]BackupSessionRow, error) {
	ok, err := s.TableExists("e2e_room_keys")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("e2e_room_keys")
	if err != nil {
		return nil, err
	}
	forwarded, verified := "0", "0"
	if hasString(columns, "forwarded_count") {
		forwarded = "coalesce(forwarded_count, 0)"
	}
	if hasString(columns, "is_verified") {
		verified = "coalesce(is_verified, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select cast(version as text), room_id, session_id,
		coalesce(first_message_index, 0), %s, %s, session_data from e2e_room_keys
		where user_id = ? order by version asc, room_id asc, session_id asc`, forwarded, verified), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the key backup sessions of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var sessions []BackupSessionRow
	for rows.Next() {
		var session BackupSessionRow
		var isVerified int
		if err := rows.Scan(&session.Version, &session.RoomID, &session.SessionID,
			&session.FirstIndex, &session.Forwarded, &isVerified, &session.Data); err != nil {
			return nil, fmt.Errorf("reading the key backup sessions of %s: %w", mxid, err)
		}
		session.Verified = isVerified != 0
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// isSecretType names the account data types that hold the pieces a client needs to unlock: the
// cross-signing private keys as ciphertext, the backup key, and the storage keys that decrypt
// them. They are called out in the report because they are the difference between a person
// keeping their verified devices and starting the web of trust over.
func isSecretType(typ string) bool {
	for _, prefix := range []string{"m.cross_signing.", "m.secret_storage.", "m.megolm_backup."} {
		if strings.HasPrefix(typ, prefix) {
			return true
		}
	}
	return false
}

// signatureHolders reads the key ids an object's signatures block names as signers, so a backup's
// auth_data can be checked against the cross-signing keys this server actually holds.
func signatureHolders(raw string) ([]string, error) {
	object, err := decodeKeyObject(raw)
	if err != nil {
		return nil, err
	}
	signers, _ := object["signatures"].(map[string]any)
	var ids []string
	for _, byKey := range signers {
		keys, _ := byKey.(map[string]any)
		for keyID := range keys {
			ids = append(ids, keyID)
		}
	}
	return ids, nil
}
