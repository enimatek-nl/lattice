package service

import (
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/unicode/norm"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Passwords that came from a Synapse are not hashes of the password this server was given.
//
// Synapse hashes the bytes `NFKC(password) + pepper`, truncated to 72 because bcrypt
// ignores anything past that (verified in synapse/handlers/auth.py, 2026-12-04), with
// `bcrypt_rounds` defaulting to 12. Lattice hashes the password as typed at cost 10. The
// stored strings are both ordinary bcrypt hashes and nothing inside `$2b$12$…` says a
// pepper was involved, so an imported hash needs to be checked the way its own server made
// it - and the two are told apart by persist.User.PasswordScheme, which the import sets and
// the first successful login clears.
//
// Clearing it matters twice. A deployment should not have to carry a pepper in its
// environment forever, and a rewrite is the only moment the plaintext is in hand. The
// rewrite keeps the cost the imported hash carries: re-hashing a migrated account at
// Lattice's own DefaultCost would lower its work factor while appearing to migrate it.

// WithSynapsePasswordPepper sets the pepper of the Synapse the imported hashes came from,
// which is `password_config.pepper` over there. It is needed only while accounts with
// scheme persist.PasswordSchemeSynapse exist: each one that signs in is rewritten here and
// stops needing it.
func WithSynapsePasswordPepper(pepper string) Option {
	return func(s *Service) { s.synapsePepper = pepper }
}

// pepperNoted keeps the hint about a missing pepper to one line per process. A wrong
// password is something a client can be asked to type again, and again, and a log that
// repeats a hint on every attempt turns an attack into a flood.
var pepperNoted sync.Map

// verifyImportedPassword checks a hash made by a Synapse, and on success replaces it with
// one made here so the pepper can be retired from the deployment.
func (s *Service) verifyImportedPassword(account *persist.User, password string) error {
	err := bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), synapseHashInput(password, s.synapsePepper))
	if err != nil {
		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			s.noteMissingPepper(account)
			return matrix.ErrForbidden("invalid credentials")
		}
		return matrix.ErrInternal(err)
	}
	return s.upgradeImportedPassword(account, password)
}

// upgradeImportedPassword replaces a verified Synapse hash with one made here, at the cost
// the imported hash was made at, and leaves the account on the NFKC scheme.
//
// Normalising on the way out is the part that matters. A hash made here over the bytes of
// this one login would make the account's password spelling-sensitive from the day it was
// migrated: Synapse has always compared NFKC(password), so a person whose accents are
// stored precomposed on one device and decomposed on another signed in fine there and would
// start failing here, silently, with nothing in the log to explain it. Keeping the scheme
// means the rule they moved from keeps applying to them, and accounts this server created
// keep the rule they were created with.
//
// A failure is logged and ignored on purpose. The password was right; refusing a login
// because a bookkeeping write did not land would turn a working sign-in into a locked-out
// person, and the next successful login tries the rewrite again.
func (s *Service) upgradeImportedPassword(account *persist.User, password string) error {
	hash, err := bcrypt.GenerateFromPassword(synapseHashInput(password, ""), importedHashCost(account.PasswordHash))
	if err != nil {
		log.Printf("service: could not rewrite the password hash of %s in Lattice's form: %v", account.ID, err)
		return nil
	}
	account.PasswordHash = string(hash)
	account.PasswordScheme = persist.PasswordSchemeNFKC
	if err := s.db.UserRepo.Save(account); err != nil {
		log.Printf("service: could not store the rewritten password hash of %s: %v", account.ID, err)
	}
	return nil
}

// verifyNormalisedPassword checks a hash this server made from an NFKC-normalised password -
// one that was imported and has since signed in. No rewrite follows: it is already here, and
// the scheme it carries is the account's own rule now.
func (s *Service) verifyNormalisedPassword(account *persist.User, password string) error {
	err := bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), synapseHashInput(password, ""))
	if err == nil {
		return nil
	}
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return matrix.ErrForbidden("invalid credentials")
	}
	return matrix.ErrInternal(err)
}

// importedHashCost reads the work factor out of a bcrypt hash. bcrypt's own cost field
// lives in the string - `$2b$12$…` says twelve - and Lattice's default is one lower than
// what current Synapse installations store, so falling back to the default without looking
// would be a downgrade dressed up as a migration.
func importedHashCost(hash string) int {
	fields := strings.Split(hash, "$")
	if len(fields) < 4 {
		return bcrypt.DefaultCost
	}
	cost, err := strconv.Atoi(fields[2])
	if err != nil || cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		return bcrypt.DefaultCost
	}
	return cost
}

// synapseHashInput reproduces the bytes Synapse handed to bcrypt: the password in NFKC,
// the pepper after it, and the 72-byte cap bcrypt applies anyway.
//
// The normalisation is not decoration. A password containing a combining accent hashes to
// different bytes under NFKC than under the string a client sent, so skipping it would
// reject a correct password for the people whose passwords happen to contain those
// characters - the kind of migration failure that is reported as "the import is broken"
// three weeks later.
func synapseHashInput(password, pepper string) []byte {
	bytes := []byte(norm.NFKC.String(password))
	bytes = append(bytes, []byte(pepper)...)
	if len(bytes) > 72 {
		bytes = bytes[:72]
	}
	return bytes
}

// noteMissingPepper says once what an operator can do about a whole class of failed
// logins: an imported account that cannot sign in with the password it is typed usually
// means the Synapse had a pepper and this server was not told.
func (s *Service) noteMissingPepper(account *persist.User) {
	if strings.TrimSpace(s.synapsePepper) != "" {
		return
	}
	if _, seen := pepperNoted.LoadOrStore(account.ID, true); seen {
		return
	}
	log.Printf("service: %s carries a Synapse password hash and no pepper is configured; "+
		"if the Synapse had a password_config.pepper, start this server with -synapse-pepper "+
		"(or LATTICE_SYNAPSE_PEPPER). Further notices of this kind are not repeated", account.ID)
}
