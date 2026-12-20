package vagrantcli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func sampleJobs() api.JobsStatus {
	when := time.Now()
	return api.JobsStatus{HeartbeatSeconds: 15,
		Slots:  []api.JobSlots{{Kind: "heavy", Used: 1, Total: 1}, {Kind: "light", Used: 0, Total: 4}},
		Memory: api.JobMemory{BudgetMiB: 12288, UsedMiB: 8192, HostMiB: 16384, Source: api.JobBudgetHost},
		Jobs: []api.Job{
			{ID: "0123abcd", Machine: "web", Name: "e2e‮", Slot: "heavy", State: "running", Source: "agent", MemoryMiB: 8192, QueuedAt: when, WaitedSecs: 3},
			{ID: "89abcdef", Machine: "db", Name: "tests", Slot: "heavy", State: "queued", Source: "agent", Position: 1, QueuedAt: when, WaitedSecs: 61},
		}}
}

// jobsFake answers the plugin's call route as the daemon does: the call of the person is {method, path, body} and the answer {status, body}.
func jobsFake(t *testing.T) *fakeWei {
	return newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/wei/1.0/environments/shop/plugins/jobs/:call" {
			return false
		}
		var req api.PluginCallRequest
		jsonOf(t, string(body), &req)
		reply := func(status int, v any) {
			b, _ := json.Marshal(v)
			syncJSON(w, api.PluginCallResult{Status: status, Body: string(b)})
		}
		switch req.Method + " " + req.Path {
		case "GET /v1/jobs":
			reply(200, sampleJobs())
		case "POST /v1/cancel":
			var id api.JobIDRequest
			jsonOf(t, req.Body, &id)
			if id.ID == "00000000" {
				reply(404, map[string]string{"error": "no such job: it ended, or the id is not one of this environment's", "field": "/id"})
				return true
			}
			reply(200, api.JobReleased{ID: id.ID, Released: true})
		case "POST /v1/move":
			var m api.JobMoveRequest
			jsonOf(t, req.Body, &m)
			st := sampleJobs()
			st.Jobs[1].Position = 1
			reply(200, st)
		default:
			return false
		}
		return true
	})
}

func TestJobsListShowsTheQueueAndCleansWhatMachinesWrote(t *testing.T) {
	t.Parallel()
	f := jobsFake(t)
	for _, args := range [][]string{{"jobs", "--env", "shop"}, {"jobs", "shop"}, {"jobs", "list", "shop"}} {
		res := f.do(args...)
		if res.code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", args, res.code, res.out, res.errOut)
		}
		contains(t, "list", res.out, "slots in use: heavy 1/1, light 0/4", "memory 8192/12288 MiB (budget from the host)", "0123abcd", "running", "queued #1", "89abcdef", "8192 MiB", "tests")
		if strings.ContainsRune(res.out, 0x202e) {
			t.Errorf("a direction character reached the terminal: %q", res.out)
		}
	}
	res := f.do("--machine-readable", "jobs", "--env", "shop")
	if res.code != 0 || !strings.Contains(res.out, "jobs-job") || !strings.Contains(res.out, "0123abcd") {
		t.Fatalf("%d %q %q", res.code, res.out, res.errOut)
	}
}

func TestJobsCancelAndMoveSendTheRequestAndSayWhatHappened(t *testing.T) {
	t.Parallel()
	f := jobsFake(t)
	res := f.do("jobs", "cancel", "0123abcd", "--env", "shop")
	if res.code != 0 || !strings.Contains(res.out+res.errOut, "Cancelled") {
		t.Fatalf("%d %q %q", res.code, res.out, res.errOut)
	}
	posts := f.calls("POST", "/plugins/jobs/:call")
	var req api.PluginCallRequest
	jsonOf(t, posts[len(posts)-1].Body, &req)
	if req.Method != "POST" || req.Path != "/v1/cancel" || !strings.Contains(req.Body, "0123abcd") {
		t.Fatalf("%+v", req)
	}
	res = f.do("jobs", "move", "89abcdef", "--first", "--env", "shop")
	if res.code != 0 || !strings.Contains(res.out+res.errOut, "number 1 in the heavy queue") {
		t.Fatalf("%d %q %q", res.code, res.out, res.errOut)
	}
	posts = f.calls("POST", "/plugins/jobs/:call")
	jsonOf(t, posts[len(posts)-1].Body, &req)
	if req.Path != "/v1/move" || !strings.Contains(req.Body, `"first":true`) {
		t.Fatalf("%+v", req)
	}
	res = f.do("jobs", "move", "89abcdef", "--before", "0123abcd", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %q %q", res.code, res.out, res.errOut)
	}
}

func TestJobsRefusalsNameWhatIsWrongBeforeOrAfterTheRequest(t *testing.T) {
	t.Parallel()
	f := jobsFake(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"jobs", "cancel", "nonsense", "--env", "shop"}, "job id"},
		{[]string{"jobs", "move", "89abcdef", "--env", "shop"}, "--first, or --before"},
		{[]string{"jobs", "move", "89abcdef", "--first", "--before", "0123abcd", "--env", "shop"}, "--first, or --before"},
		{[]string{"jobs", "move", "zz", "--first", "--env", "shop"}, "job id"},
	} {
		res := f.do(c.args...)
		if res.code == 0 || !strings.Contains(res.out+res.errOut, c.want) {
			t.Errorf("%v: %d %q %q", c.args, res.code, res.out, res.errOut)
		}
	}
	if n := len(f.calls("POST", "/plugins/jobs/:call")); n != 0 {
		t.Errorf("a refusal that can be judged here made %d requests about the job", n)
	}
	res := f.do("jobs", "cancel", "00000000", "--env", "shop")
	if res.code == 0 || !strings.Contains(res.out+res.errOut, "/id: no such job") {
		t.Errorf("the plugin's refusal is not shown with its field: %d %q %q", res.code, res.out, res.errOut)
	}
	// A plugin that is not on says how to turn it on.
	off := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if strings.HasSuffix(r.URL.Path, "/:call") {
			http.Error(w, `{"type":"error","error":"the plugin jobs is not enabled in this environment","error_code":409}`, 409)
			return true
		}
		return false
	})
	res = off.do("jobs", "--env", "shop")
	if res.code == 0 || !strings.Contains(res.out+res.errOut, "wei plugin enable jobs") {
		t.Errorf("%d %q %q", res.code, res.out, res.errOut)
	}
}
