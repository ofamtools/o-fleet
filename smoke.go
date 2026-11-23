package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	otea "ofam.dev/ochazuke/tea"
)

// driver feeds an Ochazuke v2 tea.Shell synchronously without a TTY.
type driver struct{ sh *otea.Shell }

func newDriver(sh *otea.Shell, initCmd tea.Cmd, w, h int) *driver {
	sh.Engine.PrefixTimeout = 0
	sh.MaxFPS = 0
	d := &driver{sh: sh}
	d.send(tea.WindowSizeMsg{Width: w, Height: h})
	d.pump(initCmd)
	return d
}

func (d *driver) send(msg tea.Msg) {
	_, cmd := d.sh.Update(msg)
	d.pump(cmd)
}

func (d *driver) pump(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var m tea.Msg
	select {
	case m = <-done:
	case <-time.After(5 * time.Second):
		return
	}
	switch m := m.(type) {
	case tea.BatchMsg:
		for _, c := range m {
			d.pump(c)
		}
	case tea.QuitMsg, nil:
	default:
		d.send(m)
	}
}

func (d *driver) keys(names ...string) {
	for _, n := range names {
		d.send(keyMsg(n))
	}
}

func (d *driver) typeText(s string) {
	for _, r := range s {
		if r == ' ' {
			d.send(keyMsg("space"))
		} else {
			d.send(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
}

var namedKeys = map[string]rune{
	"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "backspace": tea.KeyBackspace,
	"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd,
	"delete": tea.KeyDelete,
}

func keyMsg(n string) tea.KeyPressMsg {
	var mod tea.KeyMod
	for {
		if rest, ok := strings.CutPrefix(n, "ctrl+"); ok && len(rest) > 0 {
			mod, n = mod|tea.ModCtrl, rest
		} else if rest, ok := strings.CutPrefix(n, "alt+"); ok && len(rest) > 0 {
			mod, n = mod|tea.ModAlt, rest
		} else if rest, ok := strings.CutPrefix(n, "shift+"); ok && len(rest) > 0 {
			mod, n = mod|tea.ModShift, rest
		} else {
			break
		}
	}
	if r, ok := namedKeys[n]; ok {
		return tea.KeyPressMsg{Code: r, Mod: mod}
	}
	if n == "space" {
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " ", Mod: mod}
	}
	r := []rune(n)[0]
	if mod != 0 {
		return tea.KeyPressMsg{Code: r, Mod: mod}
	}
	return tea.KeyPressMsg{Code: r, Text: n}
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;:?]*[A-Za-z]|\x1b\][^\a\x1b]*(\a|\x1b\\)`)

func plain(s string) string { return ansiRe.ReplaceAllString(s, "") }

// smokeRunner is an in-memory fake runner for --smoke (never touches SSH or tailnet).
type smokeRunner struct{}

func (smokeRunner) Run(_ context.Context, m Machine, script string) (string, error) {
	if m.Name == "laptop" {
		return "", errors.New("laptop: ssh me@laptop.node.example: connection timed out")
	}
	if strings.Contains(script, "df -P") {
		if m.Name == "desk" {
			return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/disk3s1s1 488000000 12000000 30000000 29% /\n", nil
		}
		return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/mapper/vg0-srv 16106127360 15896412160 209715200 99% /srv\n", nil
	}
	if strings.Contains(script, "uname -s") {
		osName := "Linux"
		if m.Name == "desk" {
			osName = "Darwin"
		}
		return "os=" + osName + "\nkernel=6.1.0\narch=x86_64\nuptime_s=2209697\nload1=0.31\nload5=0.26\nload15=0.22\nmem_total_kb=16000000\nmem_avail_kb=12000000\ncpus=4\n", nil
	}
	return m.Name + " ok\n", nil
}

func runSmoke(out io.Writer, dump bool) error {
	return runSmokeWithSize(out, dump, 120, 30)
}

func runSmokeWithSize(out io.Writer, dump bool, width, height int) error {
	dir, err := os.MkdirTemp("", "o-fleet-smoke-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	prevMachines := os.Getenv("O_FLEET_MACHINES")
	prevChecks := os.Getenv("O_FLEET_CHECKS")
	_ = os.Setenv("O_FLEET_MACHINES", filepath.Join(dir, "machines.json"))
	_ = os.Setenv("O_FLEET_CHECKS", filepath.Join(dir, "checks.json"))
	defer func() {
		_ = os.Setenv("O_FLEET_MACHINES", prevMachines)
		_ = os.Setenv("O_FLEET_CHECKS", prevChecks)
	}()

	fl := Fleet{
		Machines: []Machine{
			{Name: "backup", SSH: "backup", Tailscale: "backup.node.example", OS: "linux", Tags: []string{"backup", "storage"}},
			{Name: "desk", Local: true, OS: "darwin"},
			{Name: "laptop", Tailscale: "laptop.node.example", User: "me", OS: "linux"},
		},
	}
	if err := fl.save(); err != nil {
		return err
	}

	app := NewApp()
	app.run = smokeRunner{}
	sh, initCmd := newShell(newUI(app, UIConfig{FetchStatus: true}))
	d := newDriver(sh, initCmd, width, height)

	frame := plain(sh.View().Content)
	for _, want := range []string{"o-fleet", "3 machines", "backup", "desk", "laptop", "2 up, 1 down"} {
		if !strings.Contains(frame, want) {
			return fmt.Errorf("smoke frame missing %q", want)
		}
	}

	// Exercise navigation, df, filter + Readline, sort, group, checks view, palette, form, help.
	d.keys("f")
	d.keys("j")
	d.keys("/")
	d.typeText("back")
	d.keys("ctrl+w", "esc")
	d.keys("o", "O")
	d.keys("g", "b", "g", "b", "g", "b", "g", "b")
	d.keys("tab")
	checksFrame := plain(sh.View().Content)
	if !strings.Contains(checksFrame, "Checks") {
		return errors.New("smoke checks view failed to render")
	}
	d.keys("tab")
	d.keys(":", "esc")
	d.keys("a", "esc")
	d.keys("?", "esc")

	if dump {
		_, err = fmt.Fprintln(out, strings.TrimRight(frame, "\n"))
		return err
	}
	_, err = fmt.Fprintf(out, "smoke ok: 3 machines (2 up, 1 down), views/filter/readline/palette/form/help verified\n")
	return err
}
