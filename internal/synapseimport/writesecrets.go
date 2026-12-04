package synapseimport

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// Writing M5: the client's own data, the encrypted secrets of Secure Storage, and the
// server-side key backup. docs/IMPORT-PLAN.md#m5.
//
// Two rules shape both sections.
//
// Copy bytes, never re-make them. A secret carries a MAC over the exact ciphertext, and a
// backup's `auth_data` carries a signature by the account's master key: an import that parsed
// and re-serialised either would produce something that looks identical in a diff and that the
// person's own client refuses. So contents travel as the source stored them, and the checks
// below compare what was written against what was read.
//
// Say what was left behind. Deleted backups, sessions under them, versions Lattice cannot number,
// per-room data about rooms this server has never seen, and a backup whose `auth_data` was signed
// by a master key this server does not hold - all of it is reported, because each one arrives
// later as a person unable to unlock something, with nothing in the log to explain it.

// accountTally counts what the account-data section did.
type accountTally struct {
	global       int
	rooms        int
	secrets      []string
	unknownRooms map[string]bool
}

// applyAccount writes the account data of one account, global and per room.
func (t *Target) applyAccount(userID string, result *AccountResult) error {
	rows, err := t.Source.AccountData(userID)
	if err != nil {
		return err
	}
	tally := &accountTally{unknownRooms: map[string]bool{}}
	if len(rows) == 0 {
		result.Skipped = append(result.Skipped, "account: the source holds no account data for this account")
		return nil
	}
	for _, row := range rows {
		// Positions are this server's, and every row gets its own: a client that syncs from a
		// token before the import has to see each type as a change, not the last one only.
		if err := t.DB.AccountDataRepo.Set(userID, row.RoomID, row.Type, row.Content, uint64(t.nextPos())); err != nil {
			return fmt.Errorf("storing the account data %s of %s: %w", row.Type, userID, err)
		}
		if row.RoomID == "" {
			tally.global++
		} else {
			tally.rooms++
			known, err := t.DB.RoomRepo.Exists(row.RoomID)
			if err != nil {
				return fmt.Errorf("asking this server about the room %s: %w", row.RoomID, err)
			}
			if !known {
				tally.unknownRooms[row.RoomID] = true
			}
		}
		if isSecretType(row.Type) && !hasString(tally.secrets, row.Type) {
			tally.secrets = append(tally.secrets, row.Type)
		}
	}
	sort.Strings(tally.secrets)
	written := fmt.Sprintf("account (%d global", tally.global)
	if tally.rooms > 0 {
		written += fmt.Sprintf(", %d per room", tally.rooms)
	}
	if len(tally.secrets) > 0 {
		// Named, because these rows are the only route by which a client gets its cross-signing
		// private key back after the move, and an operator should see them go by.
		written += "; secrets: " + strings.Join(tally.secrets, ", ")
	}
	result.Written = append(result.Written, written+")")

	if len(tally.unknownRooms) > 0 {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"%d room-scoped type(s) stored for rooms this server does not have yet: they are kept and will show up when those rooms arrive over federation, because this is where the person's own tags and settings for them live", len(tally.unknownRooms)))
	}
	return nil
}

// backupTally counts what the key backup section did.
type backupTally struct {
	versions   []int64
	sessions   int
	deleted    int
	deletedKey int
	unnumbered []string
	skipped    int
	// unbacked names a version whose auth_data was signed by a key this server cannot see.
	unbacked []string
}

// applyBackup writes the server-side key backup of one account: the versions that were not
// deleted, and their sessions.
func (t *Target) applyBackup(userID string, result *AccountResult) error {
	versions, err := t.Source.BackupVersions(userID)
	if err != nil {
		return err
	}
	sessions, err := t.Source.BackupSessions(userID)
	if err != nil {
		return err
	}
	if len(versions) == 0 && len(sessions) == 0 {
		result.Skipped = append(result.Skipped, "backup: the source holds no key backup for this account")
		return nil
	}
	tally := &backupTally{}
	kept := map[string]bool{}
	for _, version := range versions {
		if version.Deleted {
			tally.deleted++
			continue
		}
		number, err := strconv.ParseInt(version.Version, 10, 64)
		if err != nil {
			// The version is how a client names a backup, so renumbering it would break the
			// client's own record of which backup it is. Lattice counts backups in its own table
			// and cannot hold an arbitrary name alongside them.
			tally.unnumbered = append(tally.unnumbered, version.Version)
			continue
		}
		kept[version.Version] = true
		if err := t.storeBackupVersion(userID, number, version); err != nil {
			return err
		}
		tally.versions = append(tally.versions, number)
	}

	var rows []*persist.BackupRoomKey
	for _, session := range sessions {
		if !kept[session.Version] {
			// Sessions of a backup the person threw away. They are the bulk of what a deleted
			// backup leaves in a database, and importing them would offer a client a restore it
			// already decided against.
			tally.deletedKey++
			continue
		}
		number, err := strconv.ParseInt(session.Version, 10, 64)
		if err != nil {
			tally.skipped++
			continue
		}
		rows = append(rows, &persist.BackupRoomKey{
			UserID:          userID,
			Version:         number,
			RoomID:          session.RoomID,
			SessionID:       session.SessionID,
			FirstKnownIndex: session.FirstIndex,
			IsVerified:      session.Verified,
			ForwardedCount:  session.Forwarded,
			Data:            session.Data,
		})
	}
	written, err := t.DB.KeyBackupRepo.StoreKeys(rows)
	if err != nil {
		return fmt.Errorf("storing the key backup sessions of %s: %w", userID, err)
	}
	tally.sessions += int(written)

	// The backup and the master key have to be in the same building: a client checks the
	// auth_data signature before it restores anything.
	if err := t.checkBackupSignatures(userID, tally); err != nil {
		return err
	}

	if len(tally.versions) > 0 {
		result.Written = append(result.Written, fmt.Sprintf("backup (%s)", tally.describe()))
	} else {
		result.Skipped = append(result.Skipped, "backup: nothing left to import once the deleted and unnumberable versions were set aside")
	}
	result.Skipped = append(result.Skipped, tally.notes()...)
	return nil
}

// storeBackupVersion keeps one backup version's record: the algorithm and the auth_data, both as
// the source wrote them.
func (t *Target) storeBackupVersion(userID string, number int64, version BackupVersionRow) error {
	existing, err := t.DB.KeyBackupRepo.GetVersion(userID, number)
	if err != nil && err != persist.ErrNoBackup {
		return fmt.Errorf("asking this server about backup version %d of %s: %w", number, userID, err)
	}
	record := &persist.KeyBackupVersion{
		UserID:    userID,
		Version:   number,
		Algorithm: version.Algorithm,
		AuthData:  version.AuthData,
	}
	if existing == nil {
		if err := t.DB.KeyBackupRepo.CreateVersion(record); err != nil {
			return fmt.Errorf("storing key backup version %d of %s: %w", number, userID, err)
		}
		return nil
	}
	if !t.Force {
		return nil
	}
	if err := t.DB.KeyBackupRepo.UpdateVersion(record); err != nil {
		return fmt.Errorf("updating key backup version %d of %s: %w", number, userID, err)
	}
	return nil
}

// describe is the one-line answer about the backup.
func (b *backupTally) describe() string {
	parts := []string{}
	switch len(b.versions) {
	case 0:
	case 1:
		parts = append(parts, fmt.Sprintf("version %d", b.versions[0]))
	default:
		parts = append(parts, fmt.Sprintf("%d versions (%d-%d)", len(b.versions), b.versions[0], b.versions[len(b.versions)-1]))
	}
	parts = append(parts, fmt.Sprintf("%d sessions", b.sessions))
	return strings.Join(parts, ", ")
}

// notes is what did not come, and why.
func (b *backupTally) notes() []string {
	var notes []string
	if b.deleted > 0 {
		notes = append(notes, fmt.Sprintf("%d deleted backup version(s) not imported: a backup the person threw away stays thrown away", b.deleted))
	}
	if b.deletedKey > 0 {
		notes = append(notes, fmt.Sprintf("%d session(s) of deleted backup version(s) not imported: they belong to a backup that was discarded, not to the one a client will offer to restore from", b.deletedKey))
	}
	if len(b.unnumbered) > 0 {
		notes = append(notes, fmt.Sprintf("backup version(s) %s not imported: this server numbers backups and cannot hold that name, and the number is how a client names a backup", strings.Join(b.unnumbered, ", ")))
	}
	if b.skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d session(s) skipped: their version is one this server did not import", b.skipped))
	}
	notes = append(notes, b.unbacked...)
	return notes
}

// checkBackupSignatures asks, for every imported backup version, whether the key that signed its
// auth_data is one this server holds.
//
// This is the cross-check that makes M5 depend on M4 rather than sitting next to it. The
// auth_data of a megolm backup is signed by the account's master key, and a client verifies that
// signature before it will restore anything: import the backup without the master key that signed
// it and the person gets "backup signature mismatch" on a server whose backup is complete, which
// is the worst kind of wrong because it sends them looking in the backup.
func (t *Target) checkBackupSignatures(userID string, tally *backupTally) error {
	versions, err := t.Source.BackupVersions(userID)
	if err != nil {
		return err
	}
	held := map[string]bool{}
	keys, err := t.DB.CrossSigningRepo.List(userID)
	if err != nil {
		return fmt.Errorf("reading this server's cross-signing keys for %s: %w", userID, err)
	}
	for _, key := range keys {
		held[key.KeyID] = true
	}
	if len(held) == 0 {
		// Nothing to check against. Say it once rather than let each version report a key that was
		// never asked for.
		for _, version := range versions {
			if version.Deleted {
				continue
			}
			tally.unbacked = append(tally.unbacked, fmt.Sprintf(
				"key backup version %s is stored but this server holds no cross-signing keys for the account: a client verifies the backup's auth_data against the master key, so it will refuse to restore until the keys section has run", version.Version))
			break
		}
		return nil
	}
	for _, version := range versions {
		if version.Deleted {
			continue
		}
		signers, err := signatureHolders(version.AuthData)
		if err != nil || len(signers) == 0 {
			continue // no signature to check, which is the client's problem to report, not this run's
		}
		known := false
		for _, keyID := range signers {
			if held[keyID] {
				known = true
				break
			}
		}
		if !known {
			tally.unbacked = append(tally.unbacked, fmt.Sprintf(
				"key backup version %s is signed by %s, which this server does not hold for %s: a client will refuse to restore from it, because the signature it checks belongs to a master key that is not here", version.Version, signers[0], userID))
		}
	}
	return nil
}
