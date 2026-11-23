package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ofam.dev/ochazuke/widgets/bindings"
	"ofam.dev/oden"
)

// Tests run against a temp registry and checks file, a fake runner (no
// ssh), a fake tailscale script and a fake ssh config. No test reaches a
// real machine or the user's ~/.config.

const backupDF = `Filesystem       1024-blocks        Used   Available Capacity Mounted on
udev                 8000000           0     8000000       0% /dev
tmpfs                1600000        5000     1595000       1% /run
/dev/sda4            4000000     2500000     1300000      66% /data
/dev/sda1             262144      131072      131072      50% /boot
/dev/loop0            800000      800000           0     100% /rootfs/base
overlay             20000000     3000000    17000000      15% /
efivarfs                 192          86         102      46% /sys/firmware/efi/efivars
/dev/sda3           20000000     3000000    17000000      15% /overlay
/dev/mapper/vg0-srv 16106127360 15896412160  209715200      99% /srv
/dev/mapper/vg0-srv 16106127360 15896412160  209715200      99% /home
/dev/sdb1         4000000000  1200000000  2800000000      30% /mnt/usb
`

const macDF = `Filesystem     1024-blocks      Used  Available Capacity  Mounted on
/dev/disk3s1s1   488000000  12000000   30000000    29%    /
devfs                  248       248          0   100%    /dev
/dev/disk3s6     488000000   2000000   30000000     7%    /System/Volumes/VM
/dev/disk3s5     488000000 420000000   30000000    94%    /System/Volumes/Data
map auto_home            0         0          0   100%    /System/Volumes/Data/home
/dev/disk7s1    5860000000 440000000 5420000000     8%    /Volumes/my disk
`

const linuxStatus = "os=Linux\nkernel=6.1.0\narch=x86_64\nuptime_s=2209697\nload1=0.31\nload5=0.26\nload15=0.22\nmem_total_kb=16000000\nmem_avail_kb=12000000\ncpus=4\n"

// fakeRunner answers by machine and by a word the script contains; it
// records every script it was sent.
type fakeRunner struct {
	mu      sync.Mutex
	answers map[string]map[string]string
	down    map[string]bool
	sent    []string
}

func (f *fakeRunner) Run(_ context.Context, m Machine, script string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m.Name+": "+script)
	if f.down[m.Name] {
		return "", errors.New(m.Name + ": ssh " + m.Destination() + ": connection timed out")
	}
	for word, out := range f.answers[m.Name] {
		if strings.Contains(script, word) {
			return out, nil
		}
	}
	return "", errors.New(m.Name + ": no answer")
}

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("O_FLEET_MACHINES", filepath.Join(dir, "machines.json"))
	t.Setenv("O_FLEET_CHECKS", filepath.Join(dir, "checks.json"))
	t.Setenv("O_FLEET_SSH_CONFIG", filepath.Join(dir, "ssh_config"))
	t.Setenv("O_FLEET_TAILSCALE", filepath.Join(dir, "no-tailscale"))
	t.Setenv("O_FLEET_SSH", filepath.Join(dir, "no-ssh"))
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	return dir
}

func fake() *fakeRunner {
	return &fakeRunner{
		answers: map[string]map[string]string{
			"backup": {"df -P": backupDF, "uname -s": linuxStatus, "uname -a": "Linux backup 6.1.0 x86_64"},
			"desk":   {"df -P": macDF, "uname -s": strings.Replace(linuxStatus, "Linux", "Darwin", 1), "uname -a": "Darwin desk 23.0.0 arm64"},
		},
		down: map[string]bool{"laptop": true},
	}
}

func runCLI(t *testing.T, args ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	if err := Main(args, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, errOut.String())
	}
	return out.String()
}

func runFakeCLI(t *testing.T, f Runner, args ...string) (string, string, error) {
	t.Helper()
	a := NewApp()
	var out, errOut bytes.Buffer
	a.run, a.Stdin, a.Stdout, a.Stderr = f, strings.NewReader(""), &out, &errOut
	err := a.RunCLI(args)
	return out.String(), errOut.String(), err
}

func register(t *testing.T) {
	t.Helper()
	runCLI(t, "machine", "add", "backup", "--ssh", "backup", "--tailscale", "backup.node.example", "--tags", "backup,storage")
	runCLI(t, "machine", "add", "desk", "--local")
	runCLI(t, "machine", "add", "laptop", "--tailscale", "laptop.node.example", "--user", "me")
}

func decode[T any](t *testing.T, text string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return v
}

func TestRegistryVerbs(t *testing.T) {
	isolate(t)
	register(t)
	rows := decode[[]machineRow](t, runCLI(t, "machine", "list", "--json"))
	if len(rows) != 3 || rows[0].ID != "machine/backup" || !reflect.DeepEqual(rows[0].Tags, []string{"backup", "storage"}) || !rows[1].Local {
		t.Fatalf("%+v", rows)
	}
	if d := rows[2].Destination(); d != "me@laptop.node.example" {
		t.Fatalf("destination %q", d)
	}
	// Rename via @label= and update fields, plus prefix resolution on show.
	runCLI(t, "machine", "set", "lap", "@label=work")
	runCLI(t, "machine", "set", "work", "notes=the work laptop", "disk=/")
	show := decode[map[string]any](t, runCLI(t, "machine", "show", "wo", "--json"))
	if m := show["machine"].(map[string]any); m["notes"] != "the work laptop" || m["disk"] != "/" {
		t.Fatalf("%v", show)
	}
	runCLI(t, "machine", "remove", "work", "--yes")
	if rows := decode[[]machineRow](t, runCLI(t, "list", "--json")); len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	var out, errOut bytes.Buffer
	if err := Main([]string{"machine", "add", "backup"}, strings.NewReader(""), &out, &errOut); err == nil {
		t.Fatal("a second backup was registered")
	}
	if err := Main([]string{"machine", "add", "bad name"}, strings.NewReader(""), &out, &errOut); err == nil {
		t.Fatal("a name with a space was registered")
	}
}

func TestParseDF(t *testing.T) {
	v, err := parseDF(macDF)
	if err != nil {
		t.Fatal(err)
	}
	rows := v.([]map[string]any)
	if len(rows) != 6 || rows[4]["filesystem"] != "map auto_home" || rows[5]["mount"] != "/Volumes/my disk" || rows[5]["avail"] != int64(5420000000*1024) {
		t.Fatalf("%v", rows)
	}
	if _, err := parseDF("ssh: nope\n"); err == nil {
		t.Fatal("no df lines parsed")
	}
}

func TestDFHidesDedupesAndSorts(t *testing.T) {
	isolate(t)
	register(t)
	out, _, err := runFakeCLI(t, fake(), "machine", "df", "--machines", "backup,desk", "--format", "table")
	if err != nil {
		t.Fatal(err)
	}
	var mounts []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n")[1:] {
		f := strings.Fields(line)
		mounts = append(mounts, f[0]+":"+f[1])
	}
	want := []string{"backup:/srv", "backup:/mnt/usb", "backup:/", "backup:/data", "desk:/Volumes/my", "desk:/", "desk:/System/Volumes/Data"}
	if !reflect.DeepEqual(mounts, want) {
		t.Fatalf("mounts %v\n%s", mounts, out)
	}
	if !strings.Contains(out, "200G") || !strings.Contains(out, "15T") || !strings.Contains(out, "99%") {
		t.Fatalf("sizes\n%s", out)
	}
	// --all keeps what the check hides.
	all, _, err := runFakeCLI(t, fake(), "machine", "df", "--machines", "backup", "--all", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all, `"/home"`) || !strings.Contains(all, `"/dev"`) {
		t.Fatalf("--all\n%s", all)
	}
}

func TestDFReportsAnUnreachableMachineAsARow(t *testing.T) {
	isolate(t)
	register(t)
	out, _, err := runFakeCLI(t, fake(), "df", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "laptop: ssh me@laptop.node.example: connection timed out") {
		t.Fatalf("%s", out)
	}
}

func TestPingUnknownViaProbesNothing(t *testing.T) {
	isolate(t)
	register(t)
	f := fake()
	out, errOut, err := runFakeCLI(t, f, "ping", "backup", "--via", "bogus", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 0 {
		t.Fatalf("via=bogus probed: %q", f.sent)
	}
	if !strings.Contains(errOut, "tailscale and ssh") {
		t.Fatalf("stderr %q", errOut)
	}
	res := decode[[]pingResult](t, out)
	if len(res) != 0 {
		t.Fatalf("expected 0 results, got %+v", res)
	}
}

func TestVerbWordsReadAsMachineVerbs(t *testing.T) {
	isolate(t)
	register(t)
	t.Setenv("O_FLEET_SSH", "ssh")
	out := decode[map[string]any](t, runCLI(t, "ssh", "backup", "df", "-h", "--print", "--json"))
	if out["command"] != "ssh backup 'df -h'" {
		t.Fatalf("%v", out)
	}
	for _, w := range []string{"df", "status", "ping"} {
		var buf, errb bytes.Buffer
		if err := Main([]string{w, "--help"}, strings.NewReader(""), &buf, &errb); err != nil {
			t.Errorf("%s: %v", w, err)
		}
	}
}

func TestSSHCommandLine(t *testing.T) {
	isolate(t)
	register(t)
	t.Setenv("O_FLEET_SSH", "ssh")
	out := decode[map[string]any](t, runCLI(t, "machine", "ssh", "backup", "--command", "df -h", "--print", "--json"))
	if out["command"] != "ssh backup 'df -h'" {
		t.Fatalf("%v", out)
	}
}

func TestHuman(t *testing.T) {
	for n, want := range map[int64]string{
		512: "512B", 1024: "1.0K", 209715200 * 1024: "200G", 16106127360 * 1024: "15T",
		3089236 * 1024: "3.0G", 10*1024*1024*1024 - 1: "10G", 15195288 * 1024: "15G",
	} {
		if got := human(n); got != want {
			t.Errorf("human(%d) = %s, want %s", n, got, want)
		}
	}
	if d := duration(2209697); d != "25d 13h" {
		t.Fatal(d)
	}
}

func TestExtensionProtocolAndCLI(t *testing.T) {
	isolate(t)
	register(t)

	// catalog
	mf := decode[oden.ExtManifest](t, runCLI(t, "catalog"))
	if mf.Name != "o-fleet" || len(mf.Schemas) < 2 || mf.Schemas[0].Kind != "fleet.machine" {
		t.Fatalf("unexpected manifest: %+v", mf)
	}

	// query machines
	qr := decode[oden.ExtQueryResult](t, runCLI(t, "query", "--kind", "fleet.machine", "back"))
	if qr.Total != 1 || len(qr.Items) != 1 || qr.Items[0].ID != "backup" {
		t.Fatalf("unexpected machine query: %+v", qr)
	}

	// query checks
	qc := decode[oden.ExtQueryResult](t, runCLI(t, "query", "--kind", "fleet.check", "df"))
	if qc.Total < 1 {
		t.Fatalf("unexpected check query: %+v", qc)
	}

	// capabilities --json
	caps := decode[oden.Capabilities](t, runCLI(t, "capabilities", "--json"))
	if caps.Name != "o-fleet" || caps.Version != Version {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	// version
	if v := strings.TrimSpace(runCLI(t, "--version")); v != "o-fleet "+Version {
		t.Fatalf("version = %q", v)
	}

	// binding check
	if bc := runCLI(t, "binding", "check"); !strings.Contains(bc, "0 errors") {
		t.Fatalf("binding check = %q", bc)
	}

	// inspect actions
	if ia := runCLI(t, "inspect", "actions"); !strings.Contains(ia, "input.line.start") || !strings.Contains(ia, "machine.status") {
		t.Fatalf("inspect actions missing expected specs:\n%s", ia)
	}
}

func TestSmokeAndBindingsClean(t *testing.T) {
	isolate(t)
	// Verify default bindings have zero errors or warnings.
	analysis := bindings.AnalyzeBindings(modes, defaultBindings(), nil, commandSpecs()...)
	for i, a := range analysis {
		if len(a.Conflicts) > 0 {
			t.Errorf("binding #%d (%+v) conflicts: %+v", i, defaultBindings()[i], a.Conflicts)
		}
	}

	// Verify --smoke runs cleanly on temp fixtures without touching real SSH/tailnet.
	var out bytes.Buffer
	if err := runSmoke(&out, false); err != nil {
		t.Fatalf("runSmoke: %v", err)
	}
	if !strings.Contains(out.String(), "smoke ok") {
		t.Fatalf("unexpected smoke output: %q", out.String())
	}

	out.Reset()
	if err := runSmoke(&out, true); err != nil {
		t.Fatalf("runSmoke --dump: %v", err)
	}
	frame := out.String()
	for _, want := range []string{"3 machines", "backup", "200G free of 15T (99%) /srv", "2 up, 1 down"} {
		if !strings.Contains(frame, want) {
			t.Errorf("smoke dump missing %q\n%s", want, frame)
		}
	}
}

func TestPageInteractiveActions(t *testing.T) {
	isolate(t)
	register(t)

	app := NewApp()
	f := fake()
	app.run = f
	sh, initCmd := newShell(newUI(app, UIConfig{FetchStatus: false}))
	d := newDriver(sh, initCmd, 140, 30)

	// Move to desk and run single-machine status ('s')
	d.keys("j", "s")
	p := pageOf(sh.State)
	if _, ok := p.Status["desk"]; !ok || len(p.Status) != 1 {
		t.Fatalf("expected only desk status, got %+v", p.Status)
	}

	// Refresh all ('R')
	d.keys("R")
	p = pageOf(sh.State)
	if len(p.Status) != 3 || p.Status["laptop"].Up || !p.Status["backup"].Up {
		t.Fatalf("expected 3 statuses (laptop down, backup up), got %+v", p.Status)
	}

	// Filter with Readline (ctrl+a, alt+d, delete)
	d.keys("/")
	d.typeText("foo backup")
	d.keys("ctrl+a", "alt+d", "delete", "enter")
	p = pageOf(sh.State)
	if p.Query != "backup" || len(p.MachineGrid.Rows) != 1 || p.MachineGrid.Rows[0].ID != "backup" {
		t.Fatalf("filter after readline: query=%q rows=%+v", p.Query, p.MachineGrid.Rows)
	}
	d.keys("esc")

	// Add machine via form ('a')
	d.keys("a")
	d.typeText("edge")
	d.keys("tab")
	d.typeText("edge-ssh")
	d.keys("enter")
	fl, err := loadFleet()
	if err != nil || fl.index("edge") < 0 {
		t.Fatalf("form add failed: err=%v fleet=%+v", err, fl)
	}

	// Remove machine via confirm modal ('d', 'd', 'y')
	d.keys("d", "d", "y")
	fl, err = loadFleet()
	if err != nil || fl.index("edge") >= 0 {
		t.Fatalf("remove failed: err=%v fleet=%+v", err, fl)
	}
}
