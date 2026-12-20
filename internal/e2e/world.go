package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/box"
)

// gatherWorld lists what a scenario could leave behind. Parts that need Incus
// are skipped on a target without it.
func gatherWorld(ctx context.Context, t Target, c *client.Client) (World, error) {
	var w World
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	envs, err := c.ListEnvironments(cctx)
	if err != nil {
		return w, fmt.Errorf("list environments: %w", err)
	}
	for _, e := range envs {
		w.Environments = append(w.Environments, string(e.Name))
	}
	ops, err := c.ListOperations(cctx, "", 200)
	if err != nil {
		return w, fmt.Errorf("list operations: %w", err)
	}
	for _, o := range ops {
		if o.Status == api.OpRunning {
			w.Operations = append(w.Operations, o.ID)
		}
	}
	if t.IncusSocket() == "" {
		return w, nil
	}
	query := func(path string, out any) error {
		res, err := t.RunHost(cctx, "incus query "+shQuote(path)+" </dev/null")
		if err != nil {
			return err
		}
		if res.Code != 0 {
			return fmt.Errorf("incus query %s: %s", path, strings.TrimSpace(res.Output))
		}
		return json.Unmarshal([]byte(res.Output), out)
	}
	var insts []struct {
		Name string `json:"name"`
	}
	if err := query("/1.0/instances?recursion=1", &insts); err != nil {
		return w, err
	}
	for _, i := range insts {
		w.Instances = append(w.Instances, i.Name)
	}
	var nets []struct {
		Name    string            `json:"name"`
		Managed bool              `json:"managed"`
		Config  map[string]string `json:"config"`
	}
	if err := query("/1.0/networks?recursion=1", &nets); err != nil {
		return w, err
	}
	for _, n := range nets {
		// The private networks (prv...) and the isolated networks of environments (iso..., marked with user.wei.isolated).
		if n.Managed && n.Config["user.wei.managed"] == "true" && (strings.HasPrefix(n.Name, "prv") || strings.HasPrefix(n.Name, "iso") && n.Config["user.wei.isolated"] != "") {
			w.Networks = append(w.Networks, n.Name)
		}
	}
	var aliases []struct {
		Name string `json:"name"`
	}
	if err := query("/1.0/images/aliases?recursion=1", &aliases); err != nil {
		return w, err
	}
	for _, a := range aliases {
		if box.IsAlias(a.Name) && !isRemoteBoxCache(a.Name) {
			w.Aliases = append(w.Aliases, a.Name)
		}
	}
	sort.Strings(w.Instances)
	sort.Strings(w.Networks)
	sort.Strings(w.Aliases)
	return w, nil
}

// isRemoteBoxCache reports whether an image alias is the product's cache of an
// image server's image (provision-box/c/images:debian/13/cloud). The cache is
// kept on purpose, so it is not a leak; boxes made by `package` or box_add of
// a file are not caches.
func isRemoteBoxCache(alias string) bool {
	name, _, _, ok := box.ParseAlias(alias)
	if !ok {
		return false
	}
	if IsPreparedBox(name) {
		return true
	}
	_, _, _, remote := box.SplitRemote(name)
	return remote
}

// PreparedBoxPrefix starts the name of a box that a scenario prepares once
// (programs installed in an image) and that is kept, like the image server
// caches, for the scenarios that follow and, on the podman target, for the
// next run: the image cache saves it (test/incus/guest/envctl).
const PreparedBoxPrefix = "e2e/prepared-"

// IsPreparedBox says whether a box name is one of those.
func IsPreparedBox(name string) bool { return strings.HasPrefix(name, PreparedBoxPrefix) }

// portListening reports whether something listens on a TCP port of this
// machine, from /proc (IPv4 and IPv6).
func portListening(p int) bool {
	for _, l := range listeningPorts() {
		if l == p {
			return true
		}
	}
	return false
}

// listeningPorts returns the TCP ports in the LISTEN state, from /proc.
func listeningPorts() []int {
	seen := map[int]bool{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Scan() // header
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			i := strings.LastIndex(fields[1], ":")
			if i < 0 {
				continue
			}
			if p, err := strconv.ParseUint(fields[1][i+1:], 16, 16); err == nil {
				seen[int(p)] = true
			}
		}
		fh.Close()
	}
	var out []int
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Transients names what a snapshot operation of the daemon leaves on an
// instance only when its cleanup failed: a temporary snapshot
// (provision-tmp-*, never listed by the API) and the mark that says the
// instance was paused by an operation (user.wei.paused). Neither belongs
// on an instance once no operation is running, so unlike the objects of
// World they are looked for before the scenario's machines are destroyed.
func Transients(ctx context.Context, t Target) ([]string, error) {
	if t.IncusSocket() == "" {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := t.RunHost(cctx, "incus query '/1.0/instances?recursion=2' </dev/null")
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("incus query instances: %s", strings.TrimSpace(res.Output))
	}
	var insts []struct {
		Name      string            `json:"name"`
		Config    map[string]string `json:"config"`
		Snapshots []struct {
			Name string `json:"name"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal([]byte(res.Output), &insts); err != nil {
		return nil, err
	}
	var out []string
	for _, i := range insts {
		if v := i.Config["user.wei.paused"]; v != "" {
			out = append(out, fmt.Sprintf("instance %s: pause mark user.wei.paused=%s", i.Name, v))
		}
		for _, sn := range i.Snapshots {
			short := sn.Name
			if k := strings.LastIndex(short, "/"); k >= 0 {
				short = short[k+1:]
			}
			if strings.HasPrefix(short, api.SnapshotTempPrefix) {
				out = append(out, fmt.Sprintf("instance %s: temporary snapshot %s", i.Name, short))
			}
		}
	}
	sort.Strings(out)
	return out, nil
}
