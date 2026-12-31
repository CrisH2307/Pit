// Package command runs the /pit commands that people write in comments.
package command

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// GitHub reads the current content of an item.
type GitHub interface {
	Item(ctx context.Context, number int) (domain.Item, error)
}

// Call is one command of an approver.
type Call struct {
	store.Command
	WorkItemID int64
	Args       string
	Now        domain.Item // what GitHub said about the item just before the command ran
}

// Func does the work of one command and returns the answer for Pit's comment. It worked if the approver got what the
// command asks for and has nothing to correct. Everything it changes must go
// through the transaction. The answer must not repeat text from people. An error means that nothing was changed
// and that the command runs again later, so a mistake of the approver is an answer and not an error.
type Func func(ctx context.Context, tx pgx.Tx, c Call) (answer string, worked bool, err error)

// later holds the commands of the specification that have no code yet.
var later = []string{"confirm"}

// Run runs the waiting commands of an item, oldest first. The effects and the answers are saved together with
// the job, so a command acts exactly once.
func Run(gh GitHub, db *store.Store, isApprover func(login string) bool, known map[string]Func, log *slog.Logger) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		waiting, err := db.WaitingCommands(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		var now domain.Item
		if slices.ContainsFunc(waiting, func(c store.Command) bool { return isApprover(c.Actor) }) {
			if now, err = gh.Item(ctx, waiting[0].Item); err != nil {
				return nil, err
			}
		}
		return func(tx pgx.Tx) error {
			answered := false
			for _, c := range waiting {
				var answer string // Other people get no answer. Otherwise they could make Pit write until it reaches its limit.
				var reaction store.Reaction
				if isApprover(c.Actor) {
					var worked bool
					var err error
					if answer, worked, err = run(ctx, tx, Call{Command: c, WorkItemID: j.WorkItemID, Now: now}, known); err != nil {
						return err
					}
					if answer == "" {
						return fmt.Errorf("command %d gave no answer", c.CommentID)
					}
					answered = true
					if reaction = store.Confused; worked {
						reaction = store.ThumbsUp
					}
				} else {
					// GitHub shows nothing, so an approver whose name is wrong in the policy file finds the reason only here. If another
					// command of this job fails, the job runs again and the line comes again.
					log.Warn("Pit ignored a command, because this person is not in approvers of the policy file", "person", c.Actor, "item", c.Item)
				}
				if err := store.AnswerCommand(ctx, tx, c.CommentID, answer, reaction); err != nil {
					return err
				}
			}
			if !answered {
				return nil
			}
			return store.Request(ctx, tx, j.WorkItemID, store.Comment)
		}, nil
	}
}

func run(ctx context.Context, tx pgx.Tx, c Call, known map[string]Func) (string, bool, error) {
	if c.Edited {
		return "This command was edited, so it did not run. Write a new comment.", false, nil
	}
	name, args, _ := domain.ParseCommand(c.Body)
	if f, ok := known[name]; ok {
		c.Args = args
		return f(ctx, tx, c)
	}
	if slices.Contains(later, name) {
		return "`" + name + "` is not in this version yet.", false, nil
	}
	return "Pit does not know this command.", false, nil
}
