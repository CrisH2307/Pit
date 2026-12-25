package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Repo is the repository that Pit watches.
type Repo struct {
	ID       int64
	PolledAt time.Time // Zero until the first scan is finished.
}

// Repo returns the row for a repository and creates it if needed.
func (s *Store) Repo(ctx context.Context, fullName string) (Repo, error) {
	var r Repo
	var polled *time.Time
	_, err := s.pool.Exec(ctx, `INSERT INTO repos (full_name) VALUES (lower($1)) ON CONFLICT DO NOTHING`, fullName)
	if err == nil {
		err = s.pool.QueryRow(ctx, `SELECT id, polled_at FROM repos WHERE full_name = lower($1)`, fullName).
			Scan(&r.ID, &polled)
	}
	if err != nil {
		return Repo{}, fmt.Errorf("read repository %s: %w", fullName, err)
	}
	if polled != nil {
		r.PolledAt = *polled
	}
	return r, nil
}

// Poll is what one look at GitHub found.
type Poll struct {
	At    time.Time // GitHub's time from before the look
	Items []domain.Item
	Heads map[int]domain.Head // every open pull request
	Full  bool                // Items holds everything, so an item that is missing may be gone.
	// Commented holds the items that already have Pit's comment. Only the first poll uses it: if the database
	// was lost, the comments may be out of date.
	Commented map[int]bool
	Commands  []Command
	Target    string // the target branch, or empty if this poll did not read it
}

// SavePoll compares a poll with the database and requests a refresh for each difference. The first poll of a
// repository only records what is there. All of it is one transaction, so a crash repeats work and skips nothing.
func (s *Store) SavePoll(ctx context.Context, repoID int64, p Poll) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := LockClauses(ctx, tx); err != nil { // see Finish
			return err
		}
		var firstAt *time.Time
		if err := tx.QueryRow(ctx,
			`SELECT first_polled_at FROM repos WHERE id = $1 FOR NO KEY UPDATE`, repoID).Scan(&firstAt); err != nil {
			return err
		}
		first := firstAt == nil
		if first && !p.Full {
			return errors.New("the first poll must be a full one")
		}
		known, err := current(ctx, tx, repoID, p)
		if err != nil {
			return err
		}
		found := map[int]bool{}
		for _, seen := range p.Items {
			found[seen.Number] = true
			old, ok := known[seen.Number]
			if ok && old.item.Same(seen) {
				continue
			}
			id, err := workItem(ctx, tx, repoID, seen.Number)
			if err != nil {
				return err
			}
			if first && !ok {
				if err = insertSnapshot(ctx, tx, id, 1, seen); err == nil && p.Commented[seen.Number] {
					err = Request(ctx, tx, id, Comment)
				}
			} else {
				err = Request(ctx, tx, id, Refresh)
			}
			if err != nil {
				return err
			}
		}
		for number, old := range known {
			if found[number] {
				continue
			}
			head, open := p.Heads[number]
			moved := open && head != old.item.Head
			missing := p.Full && old.item.State != domain.Gone
			if moved || missing {
				if err := Request(ctx, tx, old.id, Refresh); err != nil {
					return err
				}
			}
		}
		if !first {
			if err := saveCommands(ctx, tx, repoID, *firstAt, p.Commands); err != nil {
				return err
			}
		}
		// The target branch decides what can be in the queue.
		if p.Target != "" {
			var same bool
			if err := tx.QueryRow(ctx, `SELECT target_branch = $2 FROM repos WHERE id = $1`, repoID, p.Target).Scan(&same); err != nil {
				return err
			}
			if !same {
				if err := showPulls(ctx, tx); err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec(ctx, `
			UPDATE repos SET polled_at = $2, first_polled_at = coalesce(first_polled_at, $2),
				target_branch = coalesce(nullif($3, ''), target_branch)
			WHERE id = $1`, repoID, p.At, p.Target)
		return err
	})
	if err != nil {
		return fmt.Errorf("save a poll: %w", err)
	}
	return nil
}

// Snapshot is the newest content of an item and its number.
type Snapshot struct {
	domain.Item
	Seq int
}

// Snapshot returns the newest snapshot of an item.
func (s *Store) Snapshot(ctx context.Context, workItemID int64) (Snapshot, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(selectCurrent, "w.id = $1"), workItemID)
	if err != nil {
		return Snapshot{}, err
	}
	st, err := pgx.CollectExactlyOneRow(rows, scanStored)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read the snapshot of item %d: %w", workItemID, err)
	}
	return Snapshot{st.item, st.seq}, nil
}

// Renumber copies the newest snapshot to a higher number. This is for a database that was lost and started
// again at 1, while GitHub already shows a later number.
func Renumber(ctx context.Context, tx pgx.Tx, workItemID int64, seq int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO snapshots (work_item_id, seq, is_pr, state, title, body, html, author, head_sha, base_branch, draft)
		SELECT work_item_id, $2, is_pr, state, title, body, html, author, head_sha, base_branch, draft FROM snapshots
		WHERE work_item_id = $1 AND seq < $2 ORDER BY seq DESC LIMIT 1`, workItemID, seq)
	return err
}

type stored struct {
	id   int64
	seq  int
	item domain.Item
}

const selectCurrent = `
	SELECT DISTINCT ON (w.id) w.id, s.seq, w.number, s.is_pr, s.state, s.title, s.body, s.html, s.author, s.head_sha, s.base_branch, s.draft
	FROM work_items w JOIN snapshots s ON s.work_item_id = w.id
	WHERE %s ORDER BY w.id, s.seq DESC`

func scanStored(row pgx.CollectableRow) (st stored, err error) {
	i := &st.item
	err = row.Scan(&st.id, &st.seq, &i.Number, &i.IsPR, &i.State, &i.Title, &i.Body, &i.HTML, &i.Author, &i.HeadSHA, &i.BaseBranch, &i.Draft)
	return st, err
}

// current returns the newest snapshot of the items that a poll can say something about, by number.
func current(ctx context.Context, tx pgx.Tx, repoID int64, p Poll) (map[int]stored, error) {
	var numbers []int // nil means all
	if !p.Full {
		numbers = slices.Collect(maps.Keys(p.Heads))
		for _, it := range p.Items {
			numbers = append(numbers, it.Number)
		}
		if numbers == nil {
			return nil, nil
		}
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(selectCurrent, "w.repo_id = $1 AND ($2::int[] IS NULL OR w.number = ANY($2))"), repoID, numbers)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanStored)
	if err != nil {
		return nil, err
	}
	known := make(map[int]stored, len(list))
	for _, st := range list {
		known[st.item.Number] = st
	}
	return known, nil
}

// Change says what is new in an item.
type Change struct {
	Any    bool
	Text   bool // The text of an issue is new or edited, or the issue is open again.
	State  bool // It was closed, opened again or deleted, for example.
	Merged bool // Pit sees for the first time that this pull request was merged.
}

// SaveItem stores what a refresh read and reports what changed. Something that was not known before is stored too,
// but it is not a change.
// It must run inside Finish, so that only the current worker can save.
func SaveItem(ctx context.Context, tx pgx.Tx, workItemID int64, it domain.Item) (Change, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(selectCurrent, "w.id = $1"), workItemID)
	if err != nil {
		return Change{}, err
	}
	old, err := pgx.CollectExactlyOneRow(rows, scanStored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Change{}, err
	}
	it.MergedAt = time.Time{} // Landed stores it.
	it.Rejected = false       // Nobody needs it later.
	if err == nil && it.State == domain.Gone {
		// Keep what the item was. Only its state is new.
		was := old.item
		was.State = domain.Gone
		it = was
	}
	if err == nil && it.Body == old.item.Body && old.item.HTML != "" {
		it.HTML = old.item.HTML // GitHub can show the same text a little differently later. That is no edit.
	}
	if err == nil && old.item == it {
		return Change{}, nil
	}
	c := Change{Any: old.seq == 0 || !old.item.Same(it), State: old.seq != 0 && old.item.State != it.State}
	edited := it.Title != old.item.Title || it.Body != old.item.Body
	c.Text = !it.IsPR && (old.seq == 0 || it.State == domain.Open && old.item.State != domain.Open ||
		edited && domain.TextHash(old.item.Title, old.item.HTML) != domain.TextHash(it.Title, it.HTML))
	if it.State == domain.Merged && old.item.State != domain.Merged {
		// GitHub can lose a pull request for a moment. That is not a second merge.
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM snapshots WHERE work_item_id = $1 AND state = 'merged')`,
			workItemID).Scan(&c.Merged); err != nil {
			return Change{}, err
		}
	}
	if err := insertSnapshot(ctx, tx, workItemID, old.seq+1, it); err != nil {
		return Change{}, err
	}
	if it.IsPR && it.State != domain.Gone && (it.State != domain.Merged || c.Merged) {
		return c, saveLinks(ctx, tx, workItemID, domain.Links(it.HTML))
	}
	return c, nil
}

// SaveHTML adds the text as GitHub shows it to a snapshot of a pull request from the first scan. It reports false if
// there is a newer snapshot. It must run inside Finish.
func SaveHTML(ctx context.Context, tx pgx.Tx, workItemID int64, seq int, html string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE snapshots SET html = $3 WHERE work_item_id = $1 AND seq = $2
			AND seq = (SELECT max(seq) FROM snapshots WHERE work_item_id = $1)`, workItemID, seq, html)
	if err != nil {
		return false, fmt.Errorf("save the text of item %d: %w", workItemID, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	return true, saveLinks(ctx, tx, workItemID, domain.Links(html))
}

func insertSnapshot(ctx context.Context, tx pgx.Tx, workItemID int64, seq int, it domain.Item) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO snapshots (work_item_id, seq, is_pr, state, title, body, html, author, head_sha, base_branch, draft)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		workItemID, seq, it.IsPR, it.State, it.Title, it.Body, it.HTML, it.Author, it.HeadSHA, it.BaseBranch, it.Draft)
	if err != nil {
		return fmt.Errorf("save a snapshot of item %d: %w", it.Number, err)
	}
	return nil
}

// workItem returns the row for an issue or pull request and creates it if needed.
func workItem(ctx context.Context, tx pgx.Tx, repoID int64, number int) (id int64, err error) {
	// An update here would lock the row and could deadlock with Finish, which locks the job first.
	if _, err := tx.Exec(ctx, `
		INSERT INTO work_items (repo_id, number) VALUES ($1, $2) ON CONFLICT DO NOTHING`, repoID, number); err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, `SELECT id FROM work_items WHERE repo_id = $1 AND number = $2`, repoID, number).Scan(&id)
	return id, err
}

// Number returns the issue or pull request number of a job's item.
func (s *Store) Number(ctx context.Context, workItemID int64) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT number FROM work_items WHERE id = $1`, workItemID).Scan(&n)
	return n, err
}

// SaveDelivery records a webhook and requests a refresh, in one transaction. A repeated delivery does nothing.
// Number is 0 if the event is not about an issue or pull request.
func (s *Store) SaveDelivery(ctx context.Context, repoID int64, deliveryID, event string, number int) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO deliveries (id, event, item_number) VALUES ($1, $2, nullif($3, 0))
			ON CONFLICT DO NOTHING`, deliveryID, event, number)
		if err != nil || tag.RowsAffected() == 0 || number == 0 {
			return err
		}
		id, err := workItem(ctx, tx, repoID, number)
		if err != nil {
			return err
		}
		return Request(ctx, tx, id, Refresh)
	})
	if err != nil {
		return fmt.Errorf("save webhook delivery %s: %w", deliveryID, err)
	}
	return nil
}
