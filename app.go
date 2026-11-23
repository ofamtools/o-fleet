package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"ofam.dev/oden"
)

// Version is the application and catalog version.
const Version = "0.2.0"

// Namespace is the singular namespace o-fleet declares.
const Namespace = "fleet"

// pingWays are the ways ping reaches a machine.
var pingWays = []string{"tailscale", "ssh"}

// App holds o-fleet's runtime dependencies shared by the CLI and the TUI.
type App struct {
	run Runner
	ssh *sshRunner

	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// NewApp constructs an App using the default SSH runner and stdio.
func NewApp() *App {
	ssh := newSSHRunner()
	return &App{
		run:    ssh,
		ssh:    ssh,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}
}

// machineRow is a machine's registry fields plus optional last status.
type machineRow struct {
	ID string `json:"id"`
	Machine
	Status *Status `json:"status,omitempty"`
}

// peerRow is a discovered tailnet machine and how it maps to the registry.
type peerRow struct {
	Peer
	Registered string  `json:"registered,omitempty"`
	SSH        string  `json:"ssh,omitempty"`
	Added      bool    `json:"added,omitempty"`
	Machine    Machine `json:"machine"`
}

func machineID(name string) string { return "machine/" + name }

// machineName strips an optional "machine/" row-id prefix.
func machineName(word string) string { return strings.TrimPrefix(word, "machine/") }

// diskCell formats a mount concisely as "200G free 99%".
func diskCell(m *Mount) string {
	if m == nil {
		return ""
	}
	return fmt.Sprintf("%s free %d%%", human(m.Avail), m.UsePct)
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func tilde(p string) string {
	if home := homeDir(); home != "" && strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

// parallel runs fn(0..n-1) concurrently and waits for all to finish.
func parallel(n int, fn func(int)) {
	done := make(chan struct{}, n)
	for i := range n {
		go func() {
			defer func() { done <- struct{}{} }()
			fn(i)
		}()
	}
	for range n {
		<-done
	}
}

// machineCandidates builds oden.Candidate items for all registered machines.
func machineCandidates(f Fleet) []oden.Candidate {
	out := make([]oden.Candidate, 0, len(f.Machines))
	for _, m := range f.Machines {
		sub := m.Via()
		if m.OS != "" {
			sub = m.OS + " · " + sub
		}
		out = append(out, oden.Candidate{
			ID:       m.Name,
			Title:    m.Name,
			Subtitle: sub,
			Badges:   slices.Clone(m.Tags),
			Data:     m,
		})
	}
	return out
}

// checkCandidates builds oden.Candidate items for all loaded checks.
func checkCandidates(checks []Check) []oden.Candidate {
	out := make([]oden.Candidate, 0, len(checks))
	for _, c := range checks {
		out = append(out, oden.Candidate{
			ID:       c.Name,
			Title:    c.Name,
			Subtitle: c.Description,
			Badges:   []string{c.Parser},
			Data:     c,
		})
	}
	return out
}

// mutate loads the fleet, applies fn, and atomically saves it back.
func (a *App) mutate(fn func(f *Fleet) (any, error)) (any, error) {
	f, err := loadFleet()
	if err != nil {
		return nil, err
	}
	out, err := fn(&f)
	if err != nil {
		return nil, err
	}
	if err := f.save(); err != nil {
		return nil, err
	}
	return out, nil
}

// discoverPeers queries tailscale status and matches peers to the registry.
func (a *App) discoverPeers(ctx context.Context, apply bool, only []string) ([]peerRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	peers, err := tailnetPeers(ctx)
	if err != nil {
		return nil, err
	}
	f, err := loadFleet()
	if err != nil {
		return nil, err
	}
	aliases := readSSHConfig()
	var rows []peerRow
	changed := false
	for _, p := range peers {
		row := peerRow{Peer: p, SSH: aliases.aliasFor(p)}
		row.Machine = Machine{
			Name:      p.Name,
			Tailscale: p.DNSName,
			IP:        p.IP,
			SSH:       row.SSH,
			OS:        strings.ToLower(p.OS),
			Local:     p.Self,
		}
		if row.Machine.Tailscale == "" {
			row.Machine.Tailscale = p.HostName
		}
		for _, m := range f.Machines {
			if m.Name == p.Name ||
				(m.IP != "" && m.IP == p.IP) ||
				(m.Tailscale != "" && (m.Tailscale == p.DNSName || m.Tailscale == p.HostName)) {
				row.Registered, row.Machine = m.Name, m
				break
			}
		}
		if apply && row.Registered == "" && (len(only) == 0 || slices.Contains(only, p.Name)) {
			if err := f.add(row.Machine); err != nil {
				return nil, err
			}
			row.Added, changed = true, true
		}
		rows = append(rows, row)
	}
	if changed {
		if err := f.save(); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// pingMachines probes each machine via tailscale or ssh.
// If via is non-empty and unknown, it probes nothing and returns an info note.
func (a *App) pingMachines(ctx context.Context, ms []Machine, via string, timeout time.Duration) ([]pingResult, string, error) {
	if via != "" && !slices.Contains(pingWays, via) {
		note := fmt.Sprintf("no %q way to ping: the ways are %s; nothing probed", via, strings.Join(pingWays, " and "))
		return []pingResult{}, note, nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	run := a.run
	out := make([]pingResult, len(ms))
	parallel(len(ms), func(i int) {
		m := ms[i]
		cctx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
		defer cancel()
		useTS := via == "tailscale" || (via == "" && !m.Local && (m.Tailscale != "" || m.IP != ""))
		if useTS {
			out[i] = tailscalePing(cctx, m, timeout)
		} else {
			out[i] = sshPing(cctx, run, m)
		}
	})
	return out, "", nil
}

// runDF runs the embedded/user df check across ms.
func (a *App) runDF(ctx context.Context, ms []Machine, all bool) ([]Mount, error) {
	checks, err := loadChecks()
	if err != nil {
		return nil, err
	}
	ch, err := findCheck(checks, "df")
	if err != nil {
		return nil, err
	}
	var out []Mount
	for _, r := range runCheck(ctx, a.run, ch, ms, all) {
		out = append(out, mountsOf(r.Machine, r)...)
	}
	return out, nil
}

// runStatus runs the status + df checks across ms in parallel.
func (a *App) runStatus(ctx context.Context, ms []Machine) ([]Status, error) {
	checks, err := loadChecks()
	if err != nil {
		return nil, err
	}
	return fleetStatus(ctx, a.run, checks, ms)
}

// runNamedCheck runs a named check across ms.
func (a *App) runNamedCheck(ctx context.Context, checkName string, ms []Machine, all bool) ([]Result, error) {
	checks, err := loadChecks()
	if err != nil {
		return nil, err
	}
	ch, err := findCheck(checks, strings.TrimPrefix(checkName, "probe/"))
	if err != nil {
		return nil, err
	}
	return runCheck(ctx, a.run, ch, ms, all), nil
}

// sshCommand builds the interactive/command argv and shell-quoted display line.
func (a *App) sshCommand(m Machine, command []string) ([]string, string) {
	argv := a.ssh.interactiveArgv(m, command)
	quoted := make([]string, len(argv))
	for i, w := range argv {
		quoted[i] = w
		if strings.ContainsAny(w, " '\"$\\|&;<>*?") {
			quoted[i] = shellQuote(w)
		}
	}
	return argv, strings.Join(quoted, " ")
}
