// Package command runs the /pit commands that people write in comments.
package command

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// Func does the work of one command and returns the answer for Pit's comment. Everything it changes must go
// through the transaction. The answer must not repeat text from people. An error means that nothing was changed
// and that the command runs again later, so a mistake of the approver is an answer and not an error.
type Func func(ctx context.Context, tx pgx.Tx, c store.Command, args string) (answer string, err error)

// later holds the commands of the specification that have no code yet.
var later = []string{"approve", "queue", "hold", "resume", "ack", "confirm", "dismiss", "retire"}

// Run runs the waiting commands of an item, oldest first. The effects and the answers are saved together with
// the job, so a command acts exactly once.
func Run(db *store.Store, isApprover func(login string) bool, known map[string]Func) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		waiting, err := db.WaitingCommands(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		return func(tx pgx.Tx) error {
			answered := false
			for _, c := range waiting {
				var answer string // Other people get no answer. Otherwise they could make Pit write until it reaches its limit.
				if isApprover(c.Actor) {
					var err error
					if answer, err = run(ctx, tx, c, known); err != nil {
						return err
					}
					if answer == "" {
						return fmt.Errorf("command %d gave no answer", c.CommentID)
					}
					answered = true
				}
				if err := store.AnswerCommand(ctx, tx, c.CommentID, answer); err != nil {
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

func run(ctx context.Context, tx pgx.Tx, c store.Command, known map[string]Func) (string, error) {
	if c.Edited {
		return "This command was edited, so it did not run. Write a new comment.", nil
	}
	name, args, _ := domain.ParseCommand(c.Body)
	if f, ok := known[name]; ok {
		return f(ctx, tx, c, args)
	}
	if slices.Contains(later, name) {
		return "`" + name + "` is not in this version yet.", nil
	}
	return "Pit does not know this command.", nil
}
