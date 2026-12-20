package incus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// lostOp is an operation whose wait ends with the client library's "Lost connection to the event listener" while it runs on in Incus.
type lostOp struct {
	client.Operation
	polls      int
	endsAfter  int
	finalError string
	refreshErr error
	cur        api.Operation
}

func (o *lostOp) WaitContext(context.Context) error {
	return errors.New("Lost connection to the event listener")
}
func (o *lostOp) Cancel() error      { return nil }
func (o *lostOp) Get() api.Operation { return o.cur }
func (o *lostOp) Refresh() error {
	if o.refreshErr != nil {
		return o.refreshErr
	}
	o.polls++
	if o.polls >= o.endsAfter {
		o.cur = api.Operation{StatusCode: api.Success}
		if o.finalError != "" {
			o.cur = api.Operation{StatusCode: api.Failure, Err: o.finalError}
		}
	} else {
		o.cur = api.Operation{StatusCode: api.Running}
	}
	return nil
}

// An operation whose event connection was closed by something else is waited for by asking, and ends as it ended (a 500 "internal error" for
// a plugin's container restart, before).
func TestAnOperationWhoseEventConnectionWasLostIsWaitedForByAsking(t *testing.T) {
	defer func(d time.Duration) { operationPoll = d }(operationPoll)
	operationPoll = time.Millisecond
	if err := wait(context.Background(), &lostOp{endsAfter: 3}); err != nil {
		t.Fatalf("a successful operation: %v", err)
	}
	if err := wait(context.Background(), &lostOp{endsAfter: 2, finalError: "Failed to start"}); err == nil || err.Error() != "Failed to start" {
		t.Fatalf("a failed one: %v", err)
	}
	// An operation that can't be asked about says what happened to the wait.
	if err := wait(context.Background(), &lostOp{refreshErr: errors.New("not found")}); err == nil || !lostListener(err) {
		t.Fatalf("one that is gone: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := wait(ctx, &lostOp{endsAfter: 1 << 30}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("one that runs on past the context: %v", err)
	}
}

// A caller's context that ended says nothing of the connection: the shared one is kept (dropping it cut every other wait, and a person was told that
// Incus is not available: `privileged_synced_folder_ids`).
func TestAContextThatEndedDoesNotDropTheConnection(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	srv, err := c.server()
	if err != nil {
		t.Fatal(err)
	}
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled, fmt.Errorf("wait: %w", context.DeadlineExceeded)} {
		err := c.call(func(client.InstanceServer) error { return cause })
		var u *UnavailableError
		if errors.As(err, &u) || !errors.Is(err, cause) {
			t.Fatalf("%v became %v", cause, err)
		}
		if again, _ := c.server(); again != srv {
			t.Fatalf("the connection was dropped for %v", cause)
		}
	}
	// A connection that failed is still dropped.
	if err := c.call(func(client.InstanceServer) error { return io.EOF }); err == nil {
		t.Fatal("no error")
	}
	if again, _ := c.server(); again == srv {
		t.Fatal("the connection that failed was kept")
	}
}
