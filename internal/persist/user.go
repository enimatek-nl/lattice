package persist

import (
	"gorm.io/gorm"
)

// User is a Matrix account on this homeserver.
type User struct {
	// ID is the full Matrix user ID, e.g. "@alice:example.com".
	ID string `json:"id" gorm:"uniqueIndex;size:255"`
	// Localpart is the part of the ID before the server name.
	Localpart string `json:"localpart" gorm:"uniqueIndex;size:128"`
	// PasswordHash is a bcrypt hash and is never serialised to clients.
	PasswordHash string `json:"-" gorm:"size:255"`
	// PasswordScheme records which input form PasswordHash was made over. Empty is this
	// server's own: the password as typed. PasswordSchemeSynapse means a hash imported
	// from a Synapse, which hashes NFKC(password) plus a pepper - so comparing it against
	// the typed password fails even when the password is right. The first successful login
	// clears it, which is what lets a deployment stop carrying that pepper.
	PasswordScheme string `json:"-" gorm:"size:32"`
	// Admin marks server administrators.
	Admin bool `json:"admin"`
	// Deactivated is set when the account was deactivated by its owner.
	Deactivated bool `json:"deactivated"`
	// Locked and Suspended are administrative flags.
	Locked    bool `json:"locked"`
	Suspended bool `json:"suspended"`
	// Guest marks accounts created with kind=guest.
	Guest bool `json:"guest"`
	// PushRulesVersion records which default push rule set the account was given. It is
	// server bookkeeping, not part of any answer, so it is not serialised: an account
	// written before a rule of the specification existed is brought up to the set the
	// running binary seeds, and this is the only place that knows it happened.
	PushRulesVersion int `json:"-"`

	gorm.Model
}

// UserRepo is the contract for user storage access.
// PasswordSchemeSynapse is the value of User.PasswordScheme for a hash that came from a
// Synapse: bcrypt over NFKC(password) plus the server's pepper. It is the only scheme
// besides Lattice's own that Lattice knows how to verify, and a hash of any other kind
// (argon2, legacy pbkdf2) is reported by the importer as needing a password reset rather
// than attempted.
const PasswordSchemeSynapse = "synapse"

// PasswordSchemeNFKC is what an imported account carries after its first successful
// sign-in: the hash is made here, over the NFKC-normalised password, which is the rule the
// Synapse it came from applied. It stays a marker rather than reverting to the empty value
// because dropping it would make the account's password spelling-sensitive the moment it was
// migrated - the person whose accents are stored one way on the old server would find half
// of their keyboards locked out weeks later, with no log line to say why.
//
// Accounts created by this server keep the empty scheme and the behaviour they always had.
const PasswordSchemeNFKC = "nfkc"

type UserRepo interface {
	Create(user *User) error
	GetByID(id string) (*User, error)
	GetByLocalpart(localpart string) (*User, error)
	Save(user *User) error
	List(limit, offset int) ([]*User, error)
	Count() (int64, error)
	// SetPushRulesVersion writes which default push rule set an account holds; see
	// [User.PushRulesVersion].
	SetPushRulesVersion(id string, version int) error
	// CountOutsideDomain counts the accounts this server cannot act for: the ones
	// whose user ID does not end in ":"+domain. A changed -server-name is what
	// produces them, and they keep authenticating while being unable to join rooms.
	CountOutsideDomain(domain string) (int64, error)
	Deactivate(id string) error
	// SetAdmin writes the administration flag and nothing else, so that an account read
	// before the write cannot carry other fields back over it.
	SetAdmin(id string, admin bool) error
	// CountAdmins counts the accounts that can answer an administrative endpoint: not
	// deactivated, and marked administrator. The command that revokes administration asks
	// it, because a server left with nobody able to administer it has no way back.
	CountAdmins() (int64, error)
}

// UserRepoImpl is the GORM backed UserRepo.
type UserRepoImpl struct {
	db *gorm.DB
}

// Create implements [UserRepo].
func (r *UserRepoImpl) Create(user *User) error {
	return r.db.Create(user).Error
}

// GetByID implements [UserRepo].
func (r *UserRepoImpl) GetByID(id string) (*User, error) {
	var user User
	err := r.db.Where("id = ?", id).First(&user).Error
	return &user, err
}

// GetByLocalpart implements [UserRepo].
func (r *UserRepoImpl) GetByLocalpart(localpart string) (*User, error) {
	var user User
	err := r.db.Where("localpart = ?", localpart).First(&user).Error
	return &user, err
}

// Save implements [UserRepo].
func (r *UserRepoImpl) Save(user *User) error {
	return r.db.Save(user).Error
}

// List implements [UserRepo].
func (r *UserRepoImpl) List(limit, offset int) ([]*User, error) {
	var users []*User
	err := r.db.Where("deactivated = ?", false).
		Order("id asc").Limit(limit).Offset(offset).Find(&users).Error
	return users, err
}

// Count implements [UserRepo].
func (r *UserRepoImpl) Count() (int64, error) {
	var n int64
	err := r.db.Model(&User{}).Where("deactivated = ?", false).Count(&n).Error
	return n, err
}

// SetPushRulesVersion implements [UserRepo]. The row is written by key rather than
// saved, so that an account loaded before the repair cannot have its other fields
// carried back over it by whoever holds it.
func (r *UserRepoImpl) SetPushRulesVersion(id string, version int) error {
	return r.db.Model(&User{}).Where("id = ?", id).
		Update("push_rules_version", version).Error
}

// CountOutsideDomain implements [UserRepo]. The domain of a user ID is what follows
// its first colon, since a localpart may not contain one; LIKE is used rather than a
// dialect's string functions, with the wildcards of the name escaped so a name cannot
// match an account it does not own.
func (r *UserRepoImpl) CountOutsideDomain(domain string) (int64, error) {
	var n int64
	err := r.db.Model(&User{}).Where("deactivated = ?", false).
		Where("id NOT LIKE ? ESCAPE '\\'", "%:"+escapeLike(domain)).Count(&n).Error
	return n, err
}

// Deactivate implements [UserRepo].
func (r *UserRepoImpl) Deactivate(id string) error {
	res := r.db.Model(&User{}).Where("id = ?", id).
		Updates(map[string]any{"deactivated": true, "password_hash": ""})
	return res.Error
}

// SetAdmin implements [UserRepo].
func (r *UserRepoImpl) SetAdmin(id string, admin bool) error {
	return r.db.Model(&User{}).Where("id = ?", id).Update("admin", admin).Error
}

// CountAdmins implements [UserRepo]. A deactivated administrator is not counted: their
// tokens stopped working, so they answer nothing.
func (r *UserRepoImpl) CountAdmins() (int64, error) {
	var n int64
	err := r.db.Model(&User{}).Where("admin = ? AND deactivated = ?", true, false).Count(&n).Error
	return n, err
}

// NewUserRepo returns the UserRepo implementation for db.
func NewUserRepo(db *gorm.DB) UserRepo {
	return &UserRepoImpl{db: db}
}
