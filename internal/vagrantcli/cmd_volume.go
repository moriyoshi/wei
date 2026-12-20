package vagrantcli

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// VolumeCmd is `volume`: files shared between the machines of an environment, and config and secret files the daemon holds
// (docs/volumes.md). A bare `volume` is `volume list`.
type VolumeCmd struct {
	List     VolumeListCmd     `cmd:"" default:"withargs" help:"Lists the volumes of the environment, with their members."`
	Show     VolumeShowCmd     `cmd:"" help:"Shows a volume: its members, how it stands on each machine, and how much it holds."`
	Create   VolumeCreateCmd   `cmd:"" help:"Makes a volume: shared (the default), config (files the machines get read-only) or secret (the same, never shown again)."`
	File     VolumeFileCmd     `cmd:"" help:"Sets, shows or removes the files of a config or secret volume."`
	Delete   VolumeDeleteCmd   `cmd:"" help:"Deletes a volume and the files in it (and its snapshots)."`
	Resize   VolumeResizeCmd   `cmd:"" help:"Changes the size (the quota) of a shared volume."`
	Snapshot VolumeSnapshotCmd `cmd:"" help:"Saves, lists, restores or deletes snapshots of a shared or config volume."`
	Export   VolumeExportCmd   `cmd:"" help:"Writes a shared or config volume, with its snapshots, to a file (a .tar.gz), or to standard output with -."`
	Import   VolumeImportCmd   `cmd:"" help:"Makes a volume from an archive that export wrote, or a tar compressed with gzip, xz or zstd (or - for standard input)."`
	Member   VolumeMemberCmd   `cmd:"" help:"Adds or removes the machines that have a volume."`
	Mount    VolumeMountCmd    `cmd:"" help:"Mounts a volume in a machine that is a member of it, at the member's path or another."`
	Unmount  VolumeUnmountCmd  `cmd:"" help:"Takes a mount away that was asked for (a member that mounts by its entry is removed with member remove)."`
	Request  VolumeRequestCmd  `cmd:"" help:"Lists, allows or denies what a machine's program asked for: a volume the machine is not a member of (when the daemon's volumes.ask_nonmembers is on)."`
	Log      VolumeLogCmd      `cmd:"" help:"Shows the last changes, mounts and refusals of the environment's volumes (same as: changes --kind volume --env ENV)."`
}

type volumeEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type VolumeListCmd struct{ volumeEnvFlag }

type VolumeShowCmd struct {
	Name string `arg:"" help:"The volume."`
	volumeEnvFlag
}

type VolumeCreateCmd struct {
	Name     string   `arg:"" help:"The volume's name."`
	Kind     string   `name:"kind" default:"shared" enum:"shared,config,secret" help:"shared (files the machines share), config (files the machines get read-only) or secret (like config; the values are never shown again and are kept in memory in the machine)."`
	Size     string   `name:"size" help:"The quota of a shared volume: 512MiB, 2GiB (default 1GiB)."`
	Members  []string `name:"member" short:"m" help:"A machine name or pattern that has it; repeat for more. Same as member add with the defaults."`
	Files    []string `name:"file" placeholder:"KEY=PATH" help:"A file of a config volume: its name in the volume and the file to read it from. Can be repeated."`
	Secrets  []string `name:"secret-from-file" placeholder:"KEY=PATH" help:"A file of a secret volume, with its value read from a file. Can be repeated."`
	SecretIn string   `name:"secret-stdin" placeholder:"KEY" help:"A file of a secret volume, with its value read from standard input."`
	volumeEnvFlag
}

type VolumeFileCmd struct {
	List VolumeFileListCmd `cmd:"" default:"withargs" help:"Lists the files of a volume with their sizes."`
	Show VolumeFileShowCmd `cmd:"" help:"Prints a file of a config volume. (A secret's value is never shown.)"`
	Set  VolumeFileSetCmd  `cmd:"" help:"Writes a file of a config or secret volume; the machines that have the volume get it at once."`
	Rm   VolumeFileRmCmd   `cmd:"" help:"Removes a file of a config or secret volume."`
}

type VolumeFileListCmd struct {
	Volume string `arg:"" help:"The volume."`
	volumeEnvFlag
}

type VolumeFileShowCmd struct {
	Volume string `arg:"" help:"The volume."`
	Key    string `arg:"" help:"The file."`
	volumeEnvFlag
}

type VolumeFileSetCmd struct {
	Volume   string `arg:"" help:"The volume."`
	Key      string `arg:"" help:"The file's name in the volume."`
	FromFile string `name:"from-file" help:"Read the contents from this file."`
	Stdin    bool   `name:"stdin" help:"Read the contents from standard input."`
	Text     string `name:"text" help:"The contents (a config volume only: what is on the command line is visible to every program on this computer and stays in the shell's history)."`
	volumeEnvFlag
}

type VolumeFileRmCmd struct {
	Volume string `arg:"" help:"The volume."`
	Key    string `arg:"" help:"The file."`
	volumeEnvFlag
}

type VolumeDeleteCmd struct {
	Name string `arg:"" help:"The volume."`
	volumeEnvFlag
}

type VolumeResizeCmd struct {
	Name string `arg:"" help:"The volume."`
	Size string `arg:"" help:"The new size: 512MiB, 2GiB. A shared volume only (a config or secret volume has a fixed limit)."`
	volumeEnvFlag
}

type VolumeSnapshotCmd struct {
	Save    VolumeSnapshotSaveCmd    `cmd:"" help:"Takes a snapshot of a volume as it is now (a shared volume's machines may be running)."`
	List    VolumeSnapshotListCmd    `cmd:"" default:"withargs" help:"Lists a volume's snapshots, newest first."`
	Restore VolumeSnapshotRestoreCmd `cmd:"" help:"Puts a volume back to a snapshot; what was written since is lost. A shared volume's machines must be stopped first."`
	Delete  VolumeSnapshotDeleteCmd  `cmd:"" help:"Deletes a snapshot."`
}

type VolumeSnapshotSaveCmd struct {
	Volume string `arg:"" help:"The volume."`
	Name   string `arg:"" help:"The snapshot's name (letters, digits, - and _)."`
	volumeEnvFlag
}

type VolumeSnapshotListCmd struct {
	Volume string `arg:"" help:"The volume."`
	volumeEnvFlag
}

type VolumeSnapshotRestoreCmd struct {
	Volume string `arg:"" help:"The volume."`
	Name   string `arg:"" help:"The snapshot."`
	volumeEnvFlag
}

type VolumeSnapshotDeleteCmd struct {
	Volume string `arg:"" help:"The volume."`
	Name   string `arg:"" help:"The snapshot."`
	volumeEnvFlag
}

type VolumeExportCmd struct {
	Volume string `arg:"" help:"The volume (a kept volume too; a secret volume is not exported)."`
	File   string `arg:"" optional:"" help:"Where to write the archive; - is standard output (default: wei-volume-ENV-VOLUME.tar.gz here, which must not exist)."`
	volumeEnvFlag
}

type VolumeImportCmd struct {
	File string `arg:"" help:"The archive (.tar.gz, .tar.xz, .tar.zst or .tar), or - for standard input. It is stored whole in the daemon's state directory first, up to its upload limit (8 GiB)."`
	Name string `name:"name" help:"The new volume's name (default: the name the archive has)."`
	volumeEnvFlag
}

type VolumeMemberCmd struct {
	Add    VolumeMemberAddCmd    `cmd:"" help:"Adds a machine (a name, or a pattern with * and ?) to a volume, or changes its entry."`
	Remove VolumeMemberRemoveCmd `cmd:"" help:"Removes a machine from a volume; its mount goes at once from a container."`
}

type VolumeMemberAddCmd struct {
	Volume   string `arg:"" help:"The volume."`
	Machine  string `arg:"" help:"The machine, or a pattern."`
	Path     string `name:"path" help:"Where it appears in the machine (default /mnt/volumes/NAME)."`
	ReadOnly bool   `name:"ro" help:"Read-only for this machine."`
	OnDemand bool   `name:"on-demand" help:"Not mounted until the machine's agent or you ask (volume mount)."`
	Owner    string `name:"owner" help:"Config and secret volumes: the user (a name or a number) that owns the files in the machine (default root)."`
	Mode     string `name:"mode" help:"Config and secret volumes: the files' permissions in the machine, octal (default 0444 config, 0400 secret)."`
	volumeEnvFlag
}

type VolumeMemberRemoveCmd struct {
	Volume  string `arg:"" help:"The volume."`
	Machine string `arg:"" help:"The member's machine, or pattern, as it was added."`
	volumeEnvFlag
}

type VolumeMountCmd struct {
	Volume  string `arg:"" help:"The volume."`
	Machine string `name:"machine" required:"" help:"The machine."`
	Path    string `name:"path" help:"Where to mount it (default: the member's path)."`
	volumeEnvFlag
}

type VolumeUnmountCmd struct {
	Volume  string `arg:"" help:"The volume."`
	Machine string `name:"machine" required:"" help:"The machine."`
	volumeEnvFlag
}

type VolumeRequestCmd struct {
	List  VolumeRequestListCmd  `cmd:"" default:"withargs" help:"Lists the requests that wait for you, and those answered in the last ten minutes."`
	Allow VolumeRequestAllowCmd `cmd:"" help:"Lets the machine have the volume: until it stops (the default), or for good as a member (--member)."`
	Deny  VolumeRequestDenyCmd  `cmd:"" help:"Refuses the request, and the same request for 30 seconds."`
}

type VolumeRequestListCmd struct{ volumeEnvFlag }

type VolumeRequestAllowCmd struct {
	ID     string `arg:"" name:"id" help:"The ID of a request (see 'volume request')."`
	Member bool   `name:"member" help:"Make the machine a member of the volume, as 'member add' does, and not only until it stops."`
	RW     bool   `name:"rw" help:"Let it write (the default is read-only). A config or secret volume is read-only whatever this says."`
	volumeEnvFlag
}

type VolumeRequestDenyCmd struct {
	ID string `arg:"" name:"id" help:"The ID of a request."`
	volumeEnvFlag
}

type VolumeLogCmd struct {
	Lines int `short:"n" name:"lines" default:"50" help:"How many of the last entries."`
	volumeEnvFlag
}

// parseVolumeSize reads "512MiB", "2GiB", "1G", "1048576" (bytes).
func parseVolumeSize(s string) (int64, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, nil
	}
	i := 0
	for i < len(t) && (t[i] >= '0' && t[i] <= '9') {
		i++
	}
	n, err := strconv.ParseInt(t[:i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("--size %q: want a number with a unit, such as 512MiB or 2GiB", s)
	}
	var mul int64
	switch strings.ToLower(strings.TrimSpace(t[i:])) {
	case "", "b":
		mul = 1
	case "k", "kb", "kib":
		mul = 1 << 10
	case "m", "mb", "mib":
		mul = 1 << 20
	case "g", "gb", "gib":
		mul = 1 << 30
	case "t", "tb", "tib":
		mul = 1 << 40
	default:
		return 0, fmt.Errorf("--size %q: the unit is KiB, MiB, GiB or TiB", s)
	}
	return n * mul, nil
}

func (s *session) volumeEnv(flag string) (string, error) {
	if err := s.daemon(false); err != nil {
		return "", err
	}
	return s.tailnetEnvOf(flag)
}

func (c *VolumeListCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	vs, err := s.cl.Volumes(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, v := range vs {
			s.ui.Record(string(v.Name), "volume", string(v.Kind), fmt.Sprint(v.SizeBytes), v.State)
		}
		return nil
	}
	if len(vs) == 0 {
		s.ui.Say("No volumes in environment " + env + ". `" + s.a.Prog + " volume create NAME` makes one.")
		return nil
	}
	for _, v := range vs {
		s.printVolume(v, false)
	}
	return nil
}

func volumeAttachWords(a api.VolumeAttachment) string {
	w := a.State
	if a.Dynamic {
		w += ", mounted on request"
	}
	if a.Reason != "" {
		w += ": " + a.Reason
	}
	return w
}

func (s *session) printVolume(v api.Volume, detail bool) {
	size := humanBytes(v.SizeBytes)
	if !v.SizeEnforced {
		size += " (not enforced by the pool)"
	}
	line := fmt.Sprintf("%-20s %-7s %s", v.Name, v.Kind, size)
	if v.Kind != api.VolumeShared {
		line = fmt.Sprintf("%-20s %-7s %d file(s), %s, generation %d", v.Name, v.Kind, len(v.Files), humanBytes(v.UsedBytes), v.Generation)
	} else if v.UsedBytes > 0 {
		line += ", holds " + humanBytes(v.UsedBytes)
	}
	if v.State != "ready" {
		line += " [" + v.State + ": " + v.Reason + "]"
	}
	s.ui.Say(line)
	if len(v.Members) == 0 {
		s.ui.Say(fmt.Sprintf("%-20s no members", ""))
	}
	for _, m := range v.Members {
		extra := ""
		if m.Mount == api.MountOnDemand {
			extra = ", on demand"
		}
		if m.Owner != "" {
			extra += ", owner " + m.Owner
		}
		if m.Mode != "" {
			extra += ", mode " + m.Mode
		}
		s.ui.Say(fmt.Sprintf("%-20s member %s at %s (%s%s) [%s]", "", m.Machine, m.Path, m.Access, extra, m.Source))
	}
	if detail {
		for _, a := range v.Attachments {
			s.ui.Say(fmt.Sprintf("%-20s %s: %s", "", a.Machine, volumeAttachWords(a)))
		}
		s.ui.Say(fmt.Sprintf("%-20s made by %s on %s", "", v.Source, v.CreatedAt.Local().Format("2006-01-02 15:04")))
	}
}

func (c *VolumeShowCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	v, err := s.cl.Volume(s.ctx, env, c.Name)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, a := range v.Attachments {
			s.ui.Record(string(a.Machine), "volume-attachment", string(v.Name), a.State, a.Path, string(a.Access))
		}
		return nil
	}
	s.printVolume(v, true)
	return nil
}

func (c *VolumeCreateCmd) Run(s *session) error {
	size, err := parseVolumeSize(c.Size)
	if err != nil {
		return err
	}
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	req := api.VolumeRequest{Name: api.Name(c.Name), Kind: api.VolumeKind(c.Kind), SizeBytes: size}
	for _, m := range c.Members {
		req.Members = append(req.Members, api.VolumeMemberSpec{Machine: m})
	}
	if req.Kind != api.VolumeConfig && len(c.Files) > 0 {
		return failf("--file is for a config volume. A secret volume takes --secret-from-file or --secret-stdin: its values are not for a command line that is kept.")
	}
	if req.Kind != api.VolumeSecret && (len(c.Secrets) > 0 || c.SecretIn != "") {
		return failf("--secret-from-file and --secret-stdin are for a secret volume (--kind secret).")
	}
	for _, kv := range c.Files {
		f, err := fileFromFlag(kv, "--file")
		if err != nil {
			return err
		}
		req.Files = append(req.Files, f)
	}
	for _, kv := range c.Secrets {
		f, err := fileFromFlag(kv, "--secret-from-file")
		if err != nil {
			return err
		}
		req.Files = append(req.Files, f)
	}
	if c.SecretIn != "" {
		key, err := fileKey(c.SecretIn, "--secret-stdin")
		if err != nil {
			return err
		}
		b, err := readLimited(s.a.Stdin, "standard input")
		if err != nil {
			return err
		}
		req.Files = append(req.Files, fileRequest(key, b))
	}
	v, err := s.cl.CreateVolume(s.ctx, env, req)
	if err != nil {
		return err
	}
	s.ui.Say("Volume " + string(v.Name) + " made.")
	if v.Kind == api.VolumeShared && !v.SizeEnforced {
		s.ui.Say("Note: the storage pool can't hold a volume to a size, so " + humanBytes(v.SizeBytes) + " is a figure and not a limit.")
	}
	return nil
}

func (c *VolumeDeleteCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DeleteVolume(s.ctx, env, c.Name); err != nil {
		return err
	}
	s.ui.Say("Volume " + c.Name + " deleted.")
	return nil
}

func (c *VolumeResizeCmd) Run(s *session) error {
	size, err := parseVolumeSize(c.Size)
	if err != nil {
		return failf("%s", strings.Replace(err.Error(), "--size ", "size ", 1))
	}
	if size <= 0 {
		return failf("size %q: give a size such as 2GiB", c.Size)
	}
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	v, err := s.cl.UpdateVolume(s.ctx, env, c.Name, api.VolumePatch{SizeBytes: size})
	if err != nil {
		return err
	}
	s.ui.Say("Volume " + string(v.Name) + " is " + humanBytes(v.SizeBytes) + " now.")
	if v.Kind == api.VolumeShared && !v.SizeEnforced {
		s.ui.Say("Note: the storage pool can't hold a volume to a size, so " + humanBytes(v.SizeBytes) + " is a figure and not a limit.")
	}
	return nil
}

func (c *VolumeSnapshotSaveCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	sn, err := s.cl.SaveVolumeSnapshot(s.ctx, env, c.Volume, c.Name)
	if err != nil {
		return err
	}
	s.ui.Say("Snapshot " + string(sn.Name) + " of volume " + c.Volume + " saved.")
	return nil
}

func (c *VolumeSnapshotListCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	list, err := s.cl.VolumeSnapshots(s.ctx, env, c.Volume)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, x := range list {
			s.ui.Record(string(x.Name), "volume-snapshot", c.Volume, x.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), fmt.Sprint(x.Files), fmt.Sprint(x.SizeBytes))
		}
		return nil
	}
	if len(list) == 0 {
		s.ui.Say("Volume " + c.Volume + " has no snapshots. `" + s.a.Prog + " volume snapshot save " + c.Volume + " NAME` takes one.")
		return nil
	}
	for _, x := range list {
		line := fmt.Sprintf("%-24s %s", x.Name, x.CreatedAt.Local().Format("2006-01-02 15:04"))
		if x.Kind == api.VolumeConfig {
			line += fmt.Sprintf("  %d file(s), %s", x.Files, humanBytes(x.SizeBytes))
		}
		s.ui.Say(line)
	}
	return nil
}

func (c *VolumeSnapshotRestoreCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if _, err := s.cl.RestoreVolumeSnapshot(s.ctx, env, c.Volume, c.Name); err != nil {
		return err
	}
	s.ui.Say("Volume " + c.Volume + " is back to snapshot " + c.Name + ".")
	return nil
}

func (c *VolumeSnapshotDeleteCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DeleteVolumeSnapshot(s.ctx, env, c.Volume, c.Name); err != nil {
		return err
	}
	s.ui.Say("Snapshot " + c.Name + " of volume " + c.Volume + " deleted.")
	return nil
}

func (c *VolumeMemberAddCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	m := api.VolumeMemberSpec{Machine: c.Machine, Path: c.Path, Owner: c.Owner, Mode: c.Mode}
	if c.ReadOnly {
		m.Access = api.VolumeRO
	}
	if c.OnDemand {
		m.Mount = api.MountOnDemand
	}
	v, err := s.cl.AddVolumeMember(s.ctx, env, c.Volume, m)
	if err != nil {
		return err
	}
	s.ui.Say("Member " + c.Machine + " added to volume " + string(v.Name) + ".")
	for _, a := range v.Attachments {
		if a.State != api.AttachAttached && a.State != api.AttachDetached {
			s.ui.Say(fmt.Sprintf("  %s: %s", a.Machine, volumeAttachWords(a)))
		}
	}
	return nil
}

func (c *VolumeMemberRemoveCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if _, err := s.cl.RemoveVolumeMember(s.ctx, env, c.Volume, c.Machine); err != nil {
		return err
	}
	s.ui.Say("Member " + c.Machine + " removed from volume " + c.Volume + ".")
	return nil
}

func (c *VolumeMountCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	mv, err := s.cl.MountVolume(s.ctx, env, c.Machine, c.Volume, c.Path)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("Volume %s is %s in %s at %s (%s).", mv.Volume, mv.State, c.Machine, mv.Path, mv.Access)
	if mv.Reason != "" {
		msg += " " + mv.Reason
	}
	s.ui.Say(msg)
	return nil
}

func (c *VolumeUnmountCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if _, err := s.cl.UnmountVolume(s.ctx, env, c.Machine, c.Volume); err != nil {
		return err
	}
	s.ui.Say("Volume " + c.Volume + " is not mounted in " + c.Machine + " any more.")
	return nil
}

func (c *VolumeLogCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	return s.printChanges(client.ChangesQuery{Environment: env, Kinds: []string{api.ChangeVolume}, Limit: min(max(c.Lines, 1), 500)}, 0)
}

// fileKey checks a file's name in a volume before anything is sent, and returns it as the daemon stores it (NFC: a name typed on a Mac
// arrives decomposed). what says which argument it was.
func fileKey(key, what string) (string, error) {
	clean, why := api.CleanVolumeKey(key)
	if why != "" {
		return "", failf("%s: the name %q %s.", what, key, why)
	}
	return clean, nil
}

// fileRequest is a file for a request: text goes as text, anything else as base64.
func fileRequest(key string, b []byte) api.VolumeFileRequest {
	if api.IsText(b) {
		t := string(b)
		return api.VolumeFileRequest{Key: key, Content: &t}
	}
	e := base64.StdEncoding.EncodeToString(b)
	return api.VolumeFileRequest{Key: key, ContentBase64: &e}
}

func fileBody(b []byte) api.VolumeFileBody {
	r := fileRequest("", b)
	return api.VolumeFileBody{Content: r.Content, ContentBase64: r.ContentBase64}
}

func readLimited(r io.Reader, what string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, api.MaxVolumeFileBytes+1))
	if err != nil {
		return nil, failf("The contents could not be read from %s.", what)
	}
	if len(b) > api.MaxVolumeFileBytes {
		return nil, failf("The contents are longer than %d bytes, the most a file of a volume has.", api.MaxVolumeFileBytes)
	}
	return b, nil
}

// fileFromFlag reads a KEY=PATH flag: the file's name in the volume and the file to read it from.
func fileFromFlag(kv, flag string) (api.VolumeFileRequest, error) {
	key, path, ok := strings.Cut(kv, "=")
	if !ok || key == "" || path == "" {
		return api.VolumeFileRequest{}, failf("%s takes KEY=PATH: the file's name in the volume and the file to read it from.", flag)
	}
	key, err := fileKey(key, flag)
	if err != nil {
		return api.VolumeFileRequest{}, err
	}
	b, err := readVolumeFile(path)
	if err != nil {
		return api.VolumeFileRequest{}, err
	}
	return fileRequest(key, b), nil
}

func readVolumeFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, failf("The file %s can't be read: %v.", path, err)
	}
	defer f.Close()
	return readLimited(f, path)
}

func (c *VolumeFileListCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	fs, err := s.cl.VolumeFiles(s.ctx, env, c.Volume)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, f := range fs.Files {
			s.ui.Record(f.Key, "volume-file", c.Volume, fmt.Sprint(f.SizeBytes))
		}
		return nil
	}
	if len(fs.Files) == 0 {
		s.ui.Say("Volume " + c.Volume + " has no files.")
		return nil
	}
	for _, f := range fs.Files {
		s.ui.Say(fmt.Sprintf("%-30s %s", f.Key, humanBytes(f.SizeBytes)))
	}
	s.ui.Say(fmt.Sprintf("%d file(s), %s, generation %d.", len(fs.Files), humanBytes(fs.TotalBytes), fs.Generation))
	return nil
}

func (c *VolumeFileShowCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	key, err := fileKey(c.Key, "the file")
	if err != nil {
		return err
	}
	fs, err := s.cl.VolumeFiles(s.ctx, env, c.Volume)
	if err != nil {
		return err
	}
	if fs.Kind == api.VolumeSecret {
		return failf("The values of a secret volume are never shown: the daemon sends them to the machines and keeps them for nothing else. `%s volume file set %s %s` replaces one.", s.a.Prog, c.Volume, c.Key)
	}
	for _, f := range fs.Files {
		if f.Key != key {
			continue
		}
		var b []byte
		switch {
		case f.Content != nil:
			b = []byte(*f.Content)
		case f.ContentBase64 != nil:
			b, _ = base64.StdEncoding.DecodeString(*f.ContentBase64)
		}
		_, err := s.a.Stdout.Write(b)
		return err
	}
	return failf("Volume %s has no file %s.", c.Volume, key)
}

func (c *VolumeFileSetCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	key, err := fileKey(c.Key, "the file's name")
	if err != nil {
		return err
	}
	n := 0
	for _, set := range []bool{c.FromFile != "", c.Stdin, c.Text != ""} {
		if set {
			n++
		}
	}
	if n > 1 {
		return failf("Give the contents one way: --from-file, --stdin or --text.")
	}
	var b []byte
	switch {
	case c.FromFile != "":
		b, err = readVolumeFile(c.FromFile)
	case c.Stdin:
		b, err = readLimited(s.a.Stdin, "standard input")
	case c.Text != "":
		// Whether it is a secret is the daemon's to say; ask, so that a value that may be one is not taken from the command line.
		var fs api.VolumeFiles
		if fs, err = s.cl.VolumeFiles(s.ctx, env, c.Volume); err == nil {
			if fs.Kind == api.VolumeSecret {
				return failf("--text is for a config volume: what is on a command line is visible to every program on this computer and stays in the shell's history. Use --from-file, --stdin, or give neither and type the value on the terminal. If you just typed a secret on a command line, delete that line from your history and make a new one.")
			}
			b = []byte(c.Text)
		}
	default:
		if !s.interactive() {
			return failf("There is no terminal to ask for the contents. Use --from-file or --stdin.")
		}
		s.ui.Prompt("Value of " + key + " (not shown): ")
		var v string
		v, err = s.a.ReadSecret(s.a.Stdin)
		s.ui.Prompt("\n")
		b = []byte(v)
	}
	if err != nil {
		return err
	}
	v, err := s.cl.SetVolumeFile(s.ctx, env, c.Volume, key, fileBody(b))
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("File %s of volume %s is set (generation %d).", key, c.Volume, v.Generation))
	return nil
}

func (c *VolumeFileRmCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	key, err := fileKey(c.Key, "the file")
	if err != nil {
		return err
	}
	if _, err := s.cl.RemoveVolumeFile(s.ctx, env, c.Volume, key); err != nil {
		return err
	}
	s.ui.Say("File " + key + " removed from volume " + c.Volume + ".")
	return nil
}

func (c *VolumeRequestListCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	rs, err := s.cl.VolumeRequests(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, r := range rs {
			s.ui.Record(r.ID, "volume-request", string(r.Machine), string(r.Volume), r.State)
		}
		return nil
	}
	if len(rs) == 0 {
		s.ui.Say("No machine of " + env + " has asked for a volume it is not a member of.")
		return nil
	}
	for _, r := range rs {
		line := fmt.Sprintf("%-8s %-9s %s asks for volume %s (%s)", r.ID, r.State, r.Machine, r.Volume, r.Kind)
		if r.Path != "" {
			line += " at " + printable(r.Path)
		}
		if r.Program != nil {
			line += fmt.Sprintf(", as the machine says: %s (pid %d, user %s)", printable(r.Program.Name), r.Program.PID, printable(r.Program.User))
		}
		if r.State == api.VolumeAskAllowed {
			line += fmt.Sprintf(" [%s, %s, by %s]", r.Scope, r.Access, r.DecidedBy)
		}
		if r.State == api.VolumeAskWaiting {
			line += ", waits until " + r.ExpiresAt.Local().Format("15:04:05")
		}
		s.ui.Say(line)
	}
	return nil
}

// printable is what the machine said, as one line without control characters.
func printable(t string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, t)
}

func (c *VolumeRequestAllowCmd) Run(s *session) error {
	d := api.VolumeAskDecision{Decision: api.VolumeAskAllow, Scope: api.VolumeAskScopeOnce, Access: api.VolumeRO}
	if c.Member {
		d.Scope = api.VolumeAskScopeMember
	}
	if c.RW {
		d.Access = api.VolumeRW
	}
	return s.volumeDecide(c.Env, c.ID, d)
}

func (c *VolumeRequestDenyCmd) Run(s *session) error {
	return s.volumeDecide(c.Env, c.ID, api.VolumeAskDecision{Decision: api.VolumeAskDeny})
}

func (s *session) volumeDecide(envFlag, id string, d api.VolumeAskDecision) error {
	env, err := s.volumeEnv(envFlag)
	if err != nil {
		return err
	}
	r, err := s.cl.DecideVolumeRequest(s.ctx, env, id, d)
	if err != nil {
		if client.IsNotFound(err) {
			return failf("No request %s in %s. See `%s volume request`.", id, env, s.a.Prog)
		}
		return err
	}
	switch r.State {
	case api.VolumeAskDenied:
		s.ui.Say(fmt.Sprintf("Refused: machine %s does not get volume %s.", r.Machine, r.Volume))
	case api.VolumeAskAllowed:
		s.ui.Say(fmt.Sprintf("Allowed (%s, %s): machine %s has volume %s.", r.Scope, r.Access, r.Machine, r.Volume))
	default:
		s.ui.Say("The request is " + r.State + ".")
	}
	return nil
}

func (c *VolumeExportCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	if c.File == "-" {
		if f, ok := s.a.Stdout.(*os.File); ok && s.a.IsTerminal(f) {
			return failf("Not writing an archive to the terminal: redirect the output (> FILE), or give a file name.")
		}
		_, err := s.cl.ExportVolume(s.ctx, env, c.Volume, s.a.Stdout)
		return err
	}
	name := c.File
	if name == "" {
		name = client.VolumeArchiveName(env, c.Volume)
	}
	if wd, err := s.a.Getwd(); err == nil && !filepath.IsAbs(name) {
		name = filepath.Join(wd, name)
	}
	// A file that exists is not overwritten; one that is not finished is not left.
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return failf("%s exists: give another file name, or - for standard output.", name)
		}
		return failf("%v", err)
	}
	n, err := s.cl.ExportVolume(s.ctx, env, c.Volume, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(name)
		return err
	}
	s.ui.Say("Volume " + c.Volume + " written to " + name + " (" + humanBytes(n) + ").")
	return nil
}

func (c *VolumeImportCmd) Run(s *session) error {
	env, err := s.volumeEnv(c.Env)
	if err != nil {
		return err
	}
	var r io.Reader = s.a.Stdin
	if c.File != "-" {
		file := c.File
		if wd, err := s.a.Getwd(); err == nil && !filepath.IsAbs(file) {
			file = filepath.Join(wd, file)
		}
		f, err := os.Open(file)
		if err != nil {
			return failf("%v", err)
		}
		defer f.Close()
		r = f
	} else if f, ok := s.a.Stdin.(*os.File); ok && s.a.IsTerminal(f) {
		return failf("Standard input is the terminal: pipe an archive in (< FILE), or give a file name.")
	}
	v, err := s.cl.ImportVolume(s.ctx, env, c.Name, r)
	if err != nil {
		return err
	}
	line := "Volume " + string(v.Name) + " made from the archive (" + string(v.Kind) + ", " + humanBytes(v.SizeBytes)
	if v.SnapshotCount > 0 {
		line += fmt.Sprintf(", %d snapshot(s)", v.SnapshotCount)
	}
	s.ui.Say(line + ").")
	if v.Kind == api.VolumeShared && !v.SizeEnforced {
		s.ui.Say("Note: the storage pool can't hold a volume to a size, so " + humanBytes(v.SizeBytes) + " is a figure and not a limit.")
	}
	s.ui.Say("It has no members: `" + s.a.Prog + " volume member add " + string(v.Name) + " MACHINE` gives it to a machine.")
	return nil
}
