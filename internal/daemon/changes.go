package daemon

import (
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// logOperation writes the change log's two lines of an operation: when it starts and when it ends. The steps are in the operation's own
// log, which the entry names by the operation's id; they are not copied. Every operation is asked for by a person (the web UI, the
// command line, an MCP client's tool), so that is its `by`. One that the daemon picks up again after a restart is `resumed`.
func (d *Daemon) logOperation(op api.Operation) {
	e := api.ChangeEntry{Environment: string(op.Environment), Kind: api.ChangeOperation, Action: string(op.Action), By: api.ByPerson, Operation: op.ID}
	for _, m := range op.Machines {
		e.Machines = append(e.Machines, string(m))
	}
	e.Subject = strings.Join(e.Machines, ", ")
	switch op.Status {
	case api.OpRunning:
		e.Outcome = api.OutcomeStarted
		if op.CreatedAt.Before(d.started) {
			e.Outcome, e.Detail = api.OutcomeStarted, "resumed after the daemon restarted"
		}
	case api.OpSucceeded:
		e.Outcome = api.OutcomeOK
	case api.OpCancelled:
		e.Outcome = api.OutcomeCancelled
	default:
		e.Outcome, e.Detail = api.OutcomeFailed, op.Error
	}
	d.changes.Add(e)
}

// Egress is the egress service, for tests of the clients of its audit (they have no traffic to make an entry).
func (d *Daemon) Egress() *egress.Service { return d.egressSvc.Load() }
