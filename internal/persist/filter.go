package persist

import (
	"strconv"

	"gorm.io/gorm"
)

// Filter is a stored sync filter definition.
type Filter struct {
	UserID   string `json:"user_id" gorm:"uniqueIndex:uq_filter_user_id;size:255"`
	FilterID string `json:"filter_id" gorm:"uniqueIndex:uq_filter_user_id;size:64"`
	Body     string `json:"-" gorm:"type:text"`

	gorm.Model
}

// FilterRepo is the contract for sync filter storage access.
type FilterRepo interface {
	Create(filter *Filter) error
	// Set stores a filter under an id that may already be taken. A migration hands back the ids
	// the source's clients already hold, and Create would answer that the id exists.
	Set(filter *Filter) error
	Get(userID, filterID string) (*Filter, error)
	NextFilterID() (string, error)
}

// FilterRepoImpl is the GORM backed FilterRepo.
type FilterRepoImpl struct {
	db *gorm.DB
}

// Create implements [FilterRepo].
func (r *FilterRepoImpl) Create(filter *Filter) error {
	return r.db.Create(filter).Error
}

// Get implements [FilterRepo].
func (r *FilterRepoImpl) Get(userID, filterID string) (*Filter, error) {
	var filter Filter
	err := r.db.Where("user_id = ? AND filter_id = ?", userID, filterID).
		First(&filter).Error
	return &filter, err
}

// NextFilterID implements [FilterRepo].
//
// The number is what a client stores and sends back on every /sync, so the set this counter must
// never hand out again is the set of filter ids clients *hold* - not merely the row ids of this
// table. That distinction is not academic: a migrated account arrives with the ids its old server
// issued (a real Synapse was found using "0" through "3"), and those ids are its clients' memory.
// A counter that reads row ids alone would happily issue "1" to the next visitor, and the person
// who migrated would find their saved filter replaced by somebody else's.
// Set implements [FilterRepo].
func (r *FilterRepoImpl) Set(filter *Filter) error {
	return r.db.Save(filter).Error
}

func (r *FilterRepoImpl) NextFilterID() (string, error) {
	var next int64
	err := r.db.Raw(`select coalesce(max(candidate), 0) + 1 from (
			select max(id) as candidate from filters
			union all
			select max(cast(filter_id as integer)) from filters where filter_id glob '[0-9]*')`).
		Scan(&next).Error
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(next, 10), nil
}

// NewFilterRepo returns the FilterRepo implementation for db.
func NewFilterRepo(db *gorm.DB) FilterRepo {
	return &FilterRepoImpl{db: db}
}
