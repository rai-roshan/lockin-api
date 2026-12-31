package focus

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound means a store has no such row for this user.
var ErrNotFound = errors.New("not found")

// Store keeps focus data. Every call is limited to one user, and returns fault.InvalidLogin when the
// user doesn't exist and that matters.
type Store interface {
	// InOwnerTx runs fn in one transaction, which commits only if fn returns nil. One user's
	// transactions run one after the other, so fn can check something and then rely on it.
	InOwnerTx(ctx context.Context, userID string, fn func(Tx) error) error

	Categories(ctx context.Context, userID string, includeArchived bool) ([]Category, error)
	// Sessions returns a page of sessions without breaks and extra time; AddBreaks fills those in.
	Sessions(ctx context.Context, userID string, page PageQuery) ([]Summary, error)
	AddBreaks(ctx context.Context, sessions []Summary) error
	// Totals sums focused time per day, and per category with the most time first.
	Totals(ctx context.Context, userID, zone, from, to string) ([]DayStat, []CategoryStat, error)
	// Streak returns the time zone the saved streak was counted in, and the streak. Either can be
	// empty.
	Streak(ctx context.Context, userID string) (zone string, saved *Streak, err error)
}

// Tx is what can be done inside InOwnerTx, for that user.
type Tx interface {
	SessionTx
	CategoryTx
	StreakTx
	// Savepoint runs fn and undoes only its work if it returns an error.
	Savepoint(ctx context.Context, fn func() error) error
}

// SessionTx reads and writes sessions and their moods.
type SessionTx interface {
	// Session finds a session by the ID the app gave it, or returns ErrNotFound.
	Session(ctx context.Context, clientID uuid.UUID) (SavedSession, error)
	// Overlaps reports whether a session with a length above zero runs between start and end.
	Overlaps(ctx context.Context, start, end time.Time) (bool, error)
	// AddSession stores a session with its breaks and extra time, but not its mood.
	AddSession(ctx context.Context, s Session) (id int64, err error)
	// AddMood reports false when the session already has a mood, which stays as it is.
	AddMood(ctx context.Context, sessionID int64, mood string, submitted time.Time) (bool, error)
	Mood(ctx context.Context, sessionID int64) (mood string, submitted time.Time, err error)
}

// CategoryTx reads and writes categories. Writes return CategoryConflict for a name that is taken.
type CategoryTx interface {
	// Category returns ErrNotFound for an unknown ID. Archived categories are found.
	Category(ctx context.Context, id int64) (Category, error)
	CountCategories(ctx context.Context, key string) (CategoryCount, error)
	AddCategory(ctx context.Context, name, key, color string) (Category, error)
	// RestoreCategory renames the category with this key, and unarchives it. An empty color keeps
	// the colour. It returns ErrNotFound when no category has the key.
	RestoreCategory(ctx context.Context, key, name, color string) (Category, error)
	// ChangeCategory returns ErrNotFound for an unknown ID.
	ChangeCategory(ctx context.Context, id int64, change CategoryChange) (Category, error)
	DeleteCategorySessions(ctx context.Context, id int64) error
}

// StreakTx reads and writes the saved streak.
type StreakTx interface {
	// Zone is the user's time zone, or empty while it isn't known.
	Zone(ctx context.Context) (string, error)
	SetZone(ctx context.Context, zone string) error
	// ActiveDays lists, in order, the days in zone with at least minimum focus time, and every day of
	// the saved run.
	ActiveDays(ctx context.Context, zone string, minimum time.Duration) ([]time.Time, error)
	// SaveStreak returns the longest run on record, which never shrinks.
	SaveStreak(ctx context.Context, s Streak) (longest int, err error)
}

// SavedSession is what later requests need to know about a stored session.
type SavedSession struct {
	ID        int64
	StartedAt time.Time
}

// PageQuery selects sessions that overlap From to To, newest first.
type PageQuery struct {
	From, To time.Time
	After    *Position // the last session of the page before, or nil
	Limit    int
}

// Position is a session's place in the history.
type Position struct {
	Start time.Time
	ID    int64
}

// CategoryCount is how many categories a user has, and whether one of them has the key asked about.
type CategoryCount struct {
	Active, All int
	Known       bool // a category has the key
	Archived    bool // and it is archived
}

// CategoryChange holds the new values; nil keeps the old one.
type CategoryChange struct {
	Name, Key, Color *string
	Archive          bool
}
