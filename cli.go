package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"ofam.dev/ochazuke/cli"
	"ofam.dev/ochazuke/core"
	"ofam.dev/oden"
)

// RunCLI builds the uniform Ochazuke v2 / Oden v2 CLI app and executes args.
func (a *App) RunCLI(args []string) error {
	app := a.newOdenApp(args)
	return app.Run(context.Background())
}

func (a *App) newOdenApp(args []string) *oden.App {
	info := cli.AppInfo{
		Name:         "o-fleet",
		Version:      Version,
		Summary:      "Register machines and run read-only checks across your fleet over SSH and Tailscale",
		Modes:        func() []core.Mode { return modes },
		Bindings:     func() []core.Binding { return defaultBindings() },
		Specs:        func() []core.CommandSpec { return commandSpecs() },
		ExportConfig: a.exportConfig,
		RunTUI:       a.runTUIFromCLI,
		RunSmoke:     runSmoke,
		Manifest:     fleetManifest(),
		Capabilities: &oden.Capabilities{
			Name:         "o-fleet",
			Version:      Version,
			Summary:      "Fleet registry and read-only remote checks over SSH and Tailscale",
			Capabilities: []string{"query", "catalog", "tui"},
		},
		Query: a.fleetQuery,
	}

	app := cli.NewApp(info, args, oden.WithStdio(a.Stdin, a.Stdout, a.Stderr))

	// Top-level commands.
	app.Add(
		a.cmdList(),
		a.cmdShow(),
		a.cmdAdd(),
		a.cmdSet(),
		a.cmdRemove(),
		a.cmdDiscover(),
		a.cmdStatus(),
		a.cmdDF(),
		a.cmdPing(),
		a.cmdSSH(),
		a.cmdCheck(),
		a.cmdMachine(),
		a.cmdTUI(),
	)

	app.HelpText = `o-fleet — fleet registry and read-only remote checks over SSH and Tailscale

Usage:
  o-fleet [tui] [--no-status] [--smoke]
  o-fleet list | show NAME | add NAME ... | set NAME ... | remove NAME
  o-fleet status [MACHINE...] | df [MACHINE...] | ping [MACHINE...] | discover [--apply]
  o-fleet ssh NAME [COMMAND...] [--print]
  o-fleet check list | show CHECK | run CHECK [MACHINE...]
  o-fleet machine <verb> ...

Files:
  ~/.config/o-fleet/machines.json ($O_FLEET_MACHINES)
  ~/.config/o-fleet/checks.json   ($O_FLEET_CHECKS)
`
	return app
}

// --- extension protocol: manifest + query + config export -------------------------

func fleetManifest() *oden.ExtManifest {
	return &oden.ExtManifest{
		Name:    "o-fleet",
		Version: Version,
		Schemas: []oden.ExtSchema{
			{
				Kind:           "fleet.machine",
				Title:          "Machine",
				Plural:         "Machines",
				DefaultColumns: []string{"name", "os", "via", "tailscale", "ip", "tags"},
				SummaryField:   "name",
				UniqueFields:   []string{"name"},
				Fields: []oden.ExtField{
					{Name: "name", Type: "string", Required: true, Description: "Machine name"},
					{Name: "ssh", Type: "string", Description: "SSH alias or destination"},
					{Name: "tailscale", Type: "string", Description: "Tailscale MagicDNS or HostName"},
					{Name: "ip", Type: "string", Description: "Tailscale IPv4 address"},
					{Name: "user", Type: "string", Description: "SSH username"},
					{Name: "local", Type: "bool", Description: "Run checks locally instead of over SSH"},
					{Name: "os", Type: "string", Description: "Operating system"},
					{Name: "disk", Type: "string", Description: "Primary mount reported by status"},
					{Name: "tags", Type: "list", Description: "Machine tags"},
					{Name: "notes", Type: "string", Description: "Free-text notes"},
					{Name: "via", Type: "string", Description: "How the machine is reached"},
				},
			},
			{
				Kind:           "fleet.check",
				Title:          "Check",
				Plural:         "Checks",
				DefaultColumns: []string{"name", "parser", "source", "description"},
				SummaryField:   "name",
				UniqueFields:   []string{"name"},
				Fields: []oden.ExtField{
					{Name: "name", Type: "string", Required: true, Description: "Check name"},
					{Name: "description", Type: "string", Description: "What the check reads"},
					{Name: "parser", Type: "string", Description: "Output parser: df, kv, lines, json, text"},
					{Name: "timeout", Type: "string", Description: "Timeout duration"},
					{Name: "source", Type: "string", Description: "default or user checks.json path"},
				},
			},
		},
		Commands: []oden.ExtCommand{
			{ID: "fleet.machine.list", Description: "List registered machines", Tags: []string{"read"}},
			{ID: "fleet.machine.show", Description: "Show one machine", Tags: []string{"read"}},
			{ID: "fleet.machine.add", Description: "Register a machine", Tags: []string{"write"}},
			{ID: "fleet.machine.set", Description: "Edit or rename a machine", Tags: []string{"write"}},
			{ID: "fleet.machine.remove", Description: "Remove a machine from the registry", Tags: []string{"destructive"}},
			{ID: "fleet.machine.status", Description: "Read status and disk summary across machines", Tags: []string{"read"}},
			{ID: "fleet.machine.df", Description: "Read disk space per mount across machines", Tags: []string{"read"}},
			{ID: "fleet.machine.ping", Description: "Ping machines via Tailscale or SSH", Tags: []string{"read"}},
			{ID: "fleet.machine.discover", Description: "Discover tailnet peers", Tags: []string{"read"}},
			{ID: "fleet.check.list", Description: "List available checks", Tags: []string{"read"}},
			{ID: "fleet.check.run", Description: "Run a check across machines", Tags: []string{"read"}},
		},
	}
}

func (a *App) fleetQuery(_ context.Context, kind string, args []string) (oden.ExtQueryResult, error) {
	needle := strings.ToLower(strings.TrimSpace(strings.Join(args, " ")))
	matches := func(hay ...string) bool {
		if needle == "" {
			return true
		}
		for _, h := range hay {
			if strings.Contains(strings.ToLower(h), needle) {
				return true
			}
		}
		return false
	}

	switch kind {
	case "", "fleet.machine", "machine":
		f, err := loadFleet()
		if err != nil {
			return oden.ExtQueryResult{}, err
		}
		items := make([]oden.ExtRecord, 0, len(f.Machines))
		for _, m := range f.Machines {
			if !matches(m.Name, m.SSH, m.Tailscale, m.IP, m.OS, m.Notes, strings.Join(m.Tags, " ")) {
				continue
			}
			tags := m.Tags
			if tags == nil {
				tags = []string{}
			}
			items = append(items, oden.ExtRecord{
				Kind: "fleet.machine",
				ID:   m.Name,
				Fields: map[string]any{
					"name":      m.Name,
					"ssh":       m.SSH,
					"tailscale": m.Tailscale,
					"ip":        m.IP,
					"user":      m.User,
					"local":     m.Local,
					"os":        m.OS,
					"disk":      m.Disk,
					"tags":      tags,
					"notes":     m.Notes,
					"via":       m.Via(),
				},
			})
		}
		return oden.ExtQueryResult{Items: items, Total: len(items)}, nil

	case "fleet.check", "check", "probe":
		checks, err := loadChecks()
		if err != nil {
			return oden.ExtQueryResult{}, err
		}
		items := make([]oden.ExtRecord, 0, len(checks))
		for _, ch := range checks {
			if !matches(ch.Name, ch.Description, ch.Parser, ch.Source) {
				continue
			}
			items = append(items, oden.ExtRecord{
				Kind: "fleet.check",
				ID:   ch.Name,
				Fields: map[string]any{
					"name":        ch.Name,
					"description": ch.Description,
					"parser":      ch.Parser,
					"timeout":     ch.Timeout,
					"source":      ch.Source,
				},
			})
		}
		return oden.ExtQueryResult{Items: items, Total: len(items)}, nil

	default:
		return oden.ExtQueryResult{}, fmt.Errorf("unknown kind %q (expected fleet.machine or fleet.check)", kind)
	}
}

func (a *App) exportConfig(jsonl bool) ([]byte, error) {
	cfg := map[string]any{
		"name":     "o-fleet",
		"version":  Version,
		"machines": machinesPath(),
		"checks":   checksPath(),
		"settings": defaultSettings,
	}
	if jsonl {
		var b strings.Builder
		for _, k := range []string{"name", "version", "machines", "checks", "settings"} {
			line, err := json.Marshal(map[string]any{"key": k, "value": cfg[k]})
			if err != nil {
				return nil, err
			}
			b.Write(line)
			b.WriteByte('\n')
		}
		return []byte(b.String()), nil
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// --- helpers for resolving machines & checks -------------------------------------

func (a *App) resolveOneMachine(c *oden.Ctx, f Fleet, query string) (Machine, error) {
	query = machineName(query)
	if m, err := f.find(query); err == nil {
		return m, nil
	}
	cand, err := c.Resolve(query, machineCandidates(f), "machine")
	if err != nil {
		return Machine{}, err
	}
	return cand.Data.(Machine), nil
}

func (a *App) resolveMachines(c *oden.Ctx, rawNames []string) ([]Machine, error) {
	f, err := loadFleet()
	if err != nil {
		return nil, err
	}
	var tokens []string
	for _, r := range rawNames {
		for _, part := range splitList(r) {
			if part == "*" {
				tokens = nil
				break
			}
			tokens = append(tokens, machineName(part))
		}
	}
	if len(tokens) == 0 {
		if len(f.Machines) == 0 {
			return nil, fmt.Errorf("no machines registered in %s (o-fleet add NAME --ssh ALIAS, or o-fleet discover)", tilde(machinesPath()))
		}
		return f.Machines, nil
	}
	out := make([]Machine, 0, len(tokens))
	for _, tok := range tokens {
		m, err := a.resolveOneMachine(c, f, tok)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (a *App) resolveOneCheck(c *oden.Ctx, checks []Check, query string) (Check, error) {
	query = strings.TrimPrefix(query, "probe/")
	if ch, err := findCheck(checks, query); err == nil {
		return ch, nil
	}
	cand, err := c.Resolve(query, checkCandidates(checks), "check")
	if err != nil {
		return Check{}, err
	}
	return cand.Data.(Check), nil
}

// --- machine commands ------------------------------------------------------------

func (a *App) cmdList() oden.Command {
	return oden.Command{
		Name:    "list",
		Aliases: []string{"ls", "machines"},
		Summary: "list registered machines",
		Usage:   "[--json|--format json|table]",
		Handle:  a.handleList,
	}
}

func (a *App) handleList(c *oden.Ctx) error {
	p, err := c.Parse(nil)
	if err != nil {
		return err
	}
	f, err := loadFleet()
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		rows := make([]machineRow, len(f.Machines))
		for i, m := range f.Machines {
			rows[i] = machineRow{ID: machineID(m.Name), Machine: m}
		}
		return c.WriteJSON(rows)
	}
	rows := make([][]string, 0, len(f.Machines))
	for _, m := range f.Machines {
		rows = append(rows, []string{m.Name, m.OS, m.Via(), m.Tailscale, m.IP, strings.Join(m.Tags, ", ")})
	}
	return c.WriteTable([]string{"machine", "os", "via", "tailscale", "ip", "tags"}, rows)
}

func (a *App) cmdShow() oden.Command {
	return oden.Command{
		Name:    "show",
		Aliases: []string{"get"},
		Summary: "show details for one machine",
		Usage:   "<machine> [--json|--format json|table]",
		Handle:  a.handleShow,
	}
}

func (a *App) handleShow(c *oden.Ctx) error {
	p, err := c.Parse(nil)
	if err != nil {
		return err
	}
	f, err := loadFleet()
	if err != nil {
		return err
	}
	m, err := a.resolveOneMachine(c, f, p.Arg(0, ""))
	if err != nil {
		return err
	}
	argv, _ := a.sshCommand(m, nil)
	if p.Format() == "json" {
		return c.WriteJSON(map[string]any{
			"machine": m,
			"via":     m.Via(),
			"ssh":     argv,
		})
	}
	rows := [][]string{
		{"name", m.Name},
		{"via", m.Via()},
		{"ssh", m.SSH},
		{"tailscale", m.Tailscale},
		{"ip", m.IP},
		{"user", m.User},
		{"local", strconv.FormatBool(m.Local)},
		{"os", m.OS},
		{"disk", m.Disk},
		{"tags", strings.Join(m.Tags, ", ")},
		{"notes", m.Notes},
	}
	return c.WriteTable([]string{"field", "value"}, rows)
}

func machineFieldParams() []oden.Parameter {
	return []oden.Parameter{
		{Name: "ssh", Type: "string", Description: "SSH destination: a ~/.ssh/config alias or host name"},
		{Name: "tailscale", Type: "string", Description: "Tailnet name (MagicDNS or HostName)"},
		{Name: "ip", Type: "string", Description: "Tailnet IPv4 address"},
		{Name: "user", Type: "string", Description: "SSH user"},
		{Name: "local", Type: "bool", Description: "Run checks locally instead of over SSH"},
		{Name: "os", Type: "string", Description: "OS name (linux, darwin, ...)"},
		{Name: "disk", Type: "string", Description: "Mount reported by status (default: largest)"},
		{Name: "tags", Type: "string", Description: "Comma-separated tags"},
		{Name: "notes", Type: "string", Description: "Free text notes"},
	}
}

func applyParsedFields(m *Machine, p oden.Parsed) {
	if p.Has("ssh") {
		m.SSH = p.String("ssh")
	}
	if p.Has("tailscale") {
		m.Tailscale = p.String("tailscale")
	}
	if p.Has("ip") {
		m.IP = p.String("ip")
	}
	if p.Has("user") {
		m.User = p.String("user")
	}
	if p.Has("local") {
		m.Local = p.Bool("local")
	}
	if p.Has("os") {
		m.OS = p.String("os")
	}
	if p.Has("disk") {
		m.Disk = p.String("disk")
	}
	if p.Has("tags") {
		m.Tags = splitList(p.String("tags"))
	}
	if p.Has("notes") {
		m.Notes = p.String("notes")
	}
}

func (a *App) cmdAdd() oden.Command {
	params := append([]oden.Parameter{{Name: "name", Type: "string", Description: "Machine name"}}, machineFieldParams()...)
	return oden.Command{
		Name:       "add",
		Aliases:    []string{"create"},
		Summary:    "register a new machine",
		Usage:      "<name> [--ssh ALIAS] [--tailscale HOST] [--ip IP] [--user USER] [--local] [--os OS] [--disk MOUNT] [--tags T1,T2] [--notes TEXT]",
		Parameters: params,
		Handle:     a.handleAdd,
	}
}

func (a *App) handleAdd(c *oden.Ctx) error {
	params := append([]oden.Parameter{{Name: "name", Type: "string", Description: "Machine name"}}, machineFieldParams()...)
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	name := p.String("name")
	if name == "" {
		name = p.Arg(0, "")
	}
	name = machineName(name)
	if name == "" {
		return c.Usage("<name> [--ssh ALIAS] [--tailscale HOST] [--local]")
	}
	m := Machine{Name: name}
	applyParsedFields(&m, p)
	if _, err := a.mutate(func(f *Fleet) (any, error) { return m, f.add(m) }); err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(m)
	}
	return c.Printf("added %s (%s)\n", m.Name, m.Via())
}

func (a *App) cmdSet() oden.Command {
	params := append([]oden.Parameter{{Name: "name", Type: "string", Description: "New name (renames machine)"}}, machineFieldParams()...)
	return oden.Command{
		Name:       "set",
		Aliases:    []string{"edit"},
		Summary:    "update fields or rename a machine",
		Usage:      "<machine> [key=value ...] [--ssh ...] [--notes ...] [--name NEW]",
		Parameters: params,
		Handle:     a.handleSet,
	}
}

func (a *App) handleSet(c *oden.Ctx) error {
	params := append([]oden.Parameter{{Name: "name", Type: "string", Description: "New name (renames machine)"}}, machineFieldParams()...)
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	pos := p.Positional()
	if len(pos) == 0 {
		return c.Usage("<machine> [key=value ...] [--notes ...]")
	}
	f, err := loadFleet()
	if err != nil {
		return err
	}
	target, err := a.resolveOneMachine(c, f, pos[0])
	if err != nil {
		return err
	}
	var updated Machine
	_, err = a.mutate(func(fl *Fleet) (any, error) {
		i := fl.index(target.Name)
		if i < 0 {
			return nil, fmt.Errorf("no machine %q", target.Name)
		}
		applyParsedFields(&fl.Machines[i], p)
		newName := ""
		if p.Has("name") {
			newName = machineName(p.String("name"))
		}
		for _, kv := range pos[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return nil, fmt.Errorf("expected key=value, got %q", kv)
			}
			switch k {
			case "@label", "name":
				newName = machineName(v)
			case "ssh", "destination":
				fl.Machines[i].SSH = v
			case "tailscale":
				fl.Machines[i].Tailscale = v
			case "ip":
				fl.Machines[i].IP = v
			case "user":
				fl.Machines[i].User = v
			case "local":
				fl.Machines[i].Local = strings.EqualFold(v, "true") || v == "1"
			case "os":
				fl.Machines[i].OS = v
			case "disk":
				fl.Machines[i].Disk = v
			case "tags":
				fl.Machines[i].Tags = splitList(v)
			case "notes":
				fl.Machines[i].Notes = v
			default:
				return nil, fmt.Errorf("unknown field %q", k)
			}
		}
		if newName != "" && newName != target.Name {
			if err := fl.rename(target.Name, newName); err != nil {
				return nil, err
			}
			i = fl.index(newName)
		}
		updated = fl.Machines[i]
		return updated, nil
	})
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(updated)
	}
	return c.Printf("updated %s (%s)\n", updated.Name, updated.Via())
}

func (a *App) cmdRemove() oden.Command {
	params := []oden.Parameter{
		{Name: "yes", Short: "y", Type: "bool", Description: "Skip confirmation prompt"},
	}
	return oden.Command{
		Name:       "remove",
		Aliases:    []string{"rm", "delete"},
		Summary:    "remove a machine from the registry (nothing remote changes)",
		Usage:      "<machine> [--yes]",
		Parameters: params,
		Handle:     a.handleRemove,
	}
}

func (a *App) handleRemove(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "yes", Short: "y", Type: "bool", Description: "Skip confirmation prompt"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	f, err := loadFleet()
	if err != nil {
		return err
	}
	target, err := a.resolveOneMachine(c, f, p.Arg(0, ""))
	if err != nil {
		return err
	}
	if !p.Bool("yes") {
		if !oden.IsTerminal(c.Stdin, c.Stdout) {
			return fmt.Errorf("removing %q requires --yes in non-interactive mode", target.Name)
		}
		fmt.Fprintf(c.Stderr, "Remove machine %s from registry? [y/N] ", target.Name)
		line, _ := bufio.NewReader(c.Stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			return fmt.Errorf("cancelled")
		}
	}
	var removed Machine
	if _, err := a.mutate(func(fl *Fleet) (any, error) {
		var rerr error
		removed, rerr = fl.remove(target.Name)
		return removed, rerr
	}); err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(map[string]any{"removed": removed})
	}
	return c.Printf("removed %s\n", removed.Name)
}

func (a *App) cmdDiscover() oden.Command {
	params := []oden.Parameter{
		{Name: "apply", Type: "bool", Description: "Register new peers (default: dry run)"},
		{Name: "only", Type: "string", Description: "With --apply, only register these comma-separated peer names"},
	}
	return oden.Command{
		Name:       "discover",
		Summary:    "discover tailnet machines via tailscale status --json",
		Usage:      "[--apply] [--only NAMES] [--json|--format json|table]",
		Parameters: params,
		Handle:     a.handleDiscover,
	}
}

func (a *App) handleDiscover(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "apply", Type: "bool", Description: "Register new peers (default: dry run)"},
		{Name: "only", Type: "string", Description: "With --apply, only register these comma-separated peer names"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	rows, err := a.discoverPeers(c.Context, p.Bool("apply"), splitList(p.String("only")))
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(rows)
	}
	trows := make([][]string, 0, len(rows))
	for _, r := range rows {
		reg := r.Registered
		switch {
		case r.Added:
			reg = "added"
		case reg == "":
			reg = "new"
		}
		online := "offline"
		if r.Online {
			online = "online"
		}
		trows = append(trows, []string{r.Name, r.IP, r.OS, online, reg, r.SSH, r.DNSName})
	}
	return c.WriteTable([]string{"name", "ip", "os", "online", "registered", "ssh", "dns"}, trows)
}

func (a *App) cmdStatus() oden.Command {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
	}
	return oden.Command{
		Name:       "status",
		Summary:    "read uptime, load, memory, and disk summary across machines",
		Usage:      "[MACHINE...] [--machines LIST] [--json|--format json|table]",
		Parameters: params,
		Handle:     a.handleStatus,
	}
}

func (a *App) handleStatus(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	raw := p.Positional()
	if m := p.String("machines"); m != "" {
		raw = append(raw, m)
	}
	ms, err := a.resolveMachines(c, raw)
	if err != nil {
		return err
	}
	sts, err := a.runStatus(c.Context, ms)
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(sts)
	}
	rows := make([][]string, 0, len(sts))
	for i, st := range sts {
		up := "down"
		if st.Up {
			up = "up"
		}
		osName := st.OS
		if osName == "" {
			osName = ms[i].OS
		}
		rows = append(rows, []string{
			st.Machine, up, duration(st.UptimeS), loadText(st), memText(st),
			diskCell(st.Disk), strings.ToLower(osName), ms[i].Via(),
		})
	}
	return c.WriteTable([]string{"machine", "up", "uptime", "load", "mem", "disk", "os", "via"}, rows)
}

func (a *App) cmdDF() oden.Command {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "all", Type: "bool", Description: "Include pseudo and system mounts"},
	}
	return oden.Command{
		Name:       "df",
		Summary:    "read disk space per mount across machines",
		Usage:      "[MACHINE...] [--machines LIST] [--all] [--json|--format json|table]",
		Parameters: params,
		Handle:     a.handleDF,
	}
}

func (a *App) handleDF(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "all", Type: "bool", Description: "Include pseudo and system mounts"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	raw := p.Positional()
	if m := p.String("machines"); m != "" {
		raw = append(raw, m)
	}
	ms, err := a.resolveMachines(c, raw)
	if err != nil {
		return err
	}
	mounts, err := a.runDF(c.Context, ms, p.Bool("all"))
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(mounts)
	}
	rows := make([][]string, 0, len(mounts))
	for _, m := range mounts {
		if m.Error != "" {
			rows = append(rows, []string{m.Machine, "-", "", "", "", "", "error: " + m.Error})
			continue
		}
		rows = append(rows, []string{
			m.Machine, m.Mount, human(m.Avail), human(m.Used), human(m.Size),
			fmt.Sprintf("%d%%", m.UsePct), m.Filesystem,
		})
	}
	return c.WriteTable([]string{"machine", "mount", "free", "used", "size", "use%", "filesystem"}, rows)
}

func (a *App) cmdPing() oden.Command {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "via", Type: "string", Description: "Probe via tailscale or ssh"},
		{Name: "timeout", Type: "string", Default: "5s", Description: "Go duration timeout (default 5s)"},
	}
	return oden.Command{
		Name:       "ping",
		Summary:    "ping machines via Tailscale or SSH",
		Usage:      "[MACHINE...] [--via tailscale|ssh] [--timeout 5s] [--json|--format json|table]",
		Parameters: params,
		Handle:     a.handlePing,
	}
}

func (a *App) handlePing(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "via", Type: "string", Description: "Probe via tailscale or ssh"},
		{Name: "timeout", Type: "string", Default: "5s", Description: "Go duration timeout (default 5s)"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	raw := p.Positional()
	if m := p.String("machines"); m != "" {
		raw = append(raw, m)
	}
	ms, err := a.resolveMachines(c, raw)
	if err != nil {
		return err
	}
	timeout, err := time.ParseDuration(p.String("timeout"))
	if err != nil {
		return fmt.Errorf("--timeout: %w", err)
	}
	results, note, err := a.pingMachines(c.Context, ms, p.String("via"), timeout)
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Fprintln(c.Stderr, note)
	}
	if p.Format() == "json" {
		return c.WriteJSON(results)
	}
	rows := make([][]string, 0, len(results))
	for _, r := range results {
		okStr := "fail"
		detail := r.Error
		if r.OK {
			okStr = "ok"
			detail = r.Detail
		}
		rows = append(rows, []string{r.Machine, r.Via, okStr, fmt.Sprintf("%dms", r.Millis), detail})
	}
	return c.WriteTable([]string{"machine", "via", "ok", "ms", "detail"}, rows)
}

func (a *App) cmdSSH() oden.Command {
	params := []oden.Parameter{
		{Name: "print", Type: "bool", Description: "Print the SSH command instead of running it"},
		{Name: "command", Type: "string", Description: "Remote command to execute"},
	}
	return oden.Command{
		Name:       "ssh",
		Summary:    "open an interactive shell or run a command on a machine over SSH",
		Usage:      "<machine> [COMMAND...] [--command CMD] [--print]",
		Parameters: params,
		Handle:     a.handleSSH,
	}
}

func (a *App) handleSSH(c *oden.Ctx) error {
	// Parse o-fleet ssh flags without choking on remote command flags like "df -h".
	var (
		printOnly bool
		jsonOut   bool
		cmdFlag   string
		pos       []string
	)
	for i := 0; i < len(c.Args); i++ {
		arg := c.Args[i]
		switch {
		case arg == "--":
			pos = append(pos, c.Args[i+1:]...)
			i = len(c.Args)
		case arg == "--print":
			printOnly = true
		case arg == "--json":
			jsonOut = true
		case arg == "--format" && i+1 < len(c.Args):
			i++
			jsonOut = c.Args[i] == "json"
		case strings.HasPrefix(arg, "--format="):
			jsonOut = strings.TrimPrefix(arg, "--format=") == "json"
		case arg == "--command" && i+1 < len(c.Args):
			i++
			cmdFlag = c.Args[i]
		case strings.HasPrefix(arg, "--command="):
			cmdFlag = strings.TrimPrefix(arg, "--command=")
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return c.Usage("<machine> [COMMAND...] [--print]")
	}
	f, err := loadFleet()
	if err != nil {
		return err
	}
	m, err := a.resolveOneMachine(c, f, pos[0])
	if err != nil {
		return err
	}
	var command []string
	if cmdFlag != "" {
		command = []string{cmdFlag}
	} else if len(pos) > 1 {
		command = []string{strings.Join(pos[1:], " ")}
	}
	argv, cmdLine := a.sshCommand(m, command)
	if printOnly {
		if jsonOut {
			return c.WriteJSON(map[string]any{
				"machine": m.Name,
				"argv":    argv,
				"command": cmdLine,
			})
		}
		return c.Println(cmdLine)
	}
	cmd := exec.CommandContext(c.Context, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Stdin, c.Stdout, c.Stderr
	return cmd.Run()
}

// --- check / probe commands ------------------------------------------------------

func (a *App) cmdCheck() oden.Command {
	runParams := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "all", Type: "bool", Description: "Keep hidden/deduped rows"},
	}
	return oden.Command{
		Name:    "check",
		Aliases: []string{"probe", "checks"},
		Summary: "list, inspect, and run fleet checks",
		Children: []oden.Command{
			{
				Name:    "list",
				Aliases: []string{"ls"},
				Summary: "list available checks (embedded defaults + user checks.json)",
				Usage:   "[--json|--format json|table]",
				Handle:  a.handleCheckList,
			},
			{
				Name:    "show",
				Aliases: []string{"get"},
				Summary: "show one check and the POSIX sh script it runs",
				Usage:   "<check> [--json|--format json|table]",
				Handle:  a.handleCheckShow,
			},
			{
				Name:       "run",
				Summary:    "run a check across machines",
				Usage:      "<check> [MACHINE...] [--machines LIST] [--all] [--json|--format json|table]",
				Parameters: runParams,
				Handle:     a.handleCheckRun,
			},
		},
	}
}

func (a *App) handleCheckList(c *oden.Ctx) error {
	p, err := c.Parse(nil)
	if err != nil {
		return err
	}
	checks, err := loadChecks()
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(checks)
	}
	rows := make([][]string, 0, len(checks))
	for _, ch := range checks {
		src := ch.Source
		if src != "default" {
			src = tilde(src)
		}
		rows = append(rows, []string{ch.Name, ch.Parser, src, ch.Description})
	}
	return c.WriteTable([]string{"check", "parser", "source", "description"}, rows)
}

func (a *App) handleCheckShow(c *oden.Ctx) error {
	p, err := c.Parse(nil)
	if err != nil {
		return err
	}
	checks, err := loadChecks()
	if err != nil {
		return err
	}
	ch, err := a.resolveOneCheck(c, checks, p.Arg(0, ""))
	if err != nil {
		return err
	}
	if p.Format() == "json" {
		return c.WriteJSON(map[string]any{"check": ch, "script": ch.RemoteScript()})
	}
	return c.Printf("check:       %s\nparser:      %s\nsource:      %s\ndescription: %s\n\n%s\n",
		ch.Name, ch.Parser, ch.Source, ch.Description, ch.RemoteScript())
}

func (a *App) handleCheckRun(c *oden.Ctx) error {
	params := []oden.Parameter{
		{Name: "machines", Type: "string", Description: "Comma-separated machine names (or * for all)"},
		{Name: "all", Type: "bool", Description: "Keep hidden/deduped rows"},
	}
	p, err := c.Parse(params)
	if err != nil {
		return err
	}
	pos := p.Positional()
	if len(pos) == 0 {
		return c.Usage("<check> [MACHINE...] [--all]")
	}
	checks, err := loadChecks()
	if err != nil {
		return err
	}
	ch, err := a.resolveOneCheck(c, checks, pos[0])
	if err != nil {
		return err
	}
	raw := pos[1:]
	if m := p.String("machines"); m != "" {
		raw = append(raw, m)
	}
	ms, err := a.resolveMachines(c, raw)
	if err != nil {
		return err
	}
	results := runCheck(c.Context, a.run, ch, ms, p.Bool("all"))
	if p.Format() == "json" {
		return c.WriteJSON(results)
	}
	rows := make([][]string, 0, len(results))
	for _, r := range results {
		okStr := "ok"
		summary := ""
		if !r.OK {
			okStr = "error"
			summary = r.Error
		} else {
			summary = summarizeResultValue(r.Value)
		}
		rows = append(rows, []string{r.Machine, r.Check, okStr, fmt.Sprintf("%dms", r.Millis), summary})
	}
	return c.WriteTable([]string{"machine", "check", "ok", "ms", "value"}, rows)
}

func summarizeResultValue(v any) string {
	switch x := v.(type) {
	case string:
		return firstLine(x, "")
	case []string:
		if len(x) == 0 {
			return "(empty)"
		}
		return fmt.Sprintf("%d lines: %s", len(x), x[0])
	case []map[string]any:
		return fmt.Sprintf("%d rows", len(x))
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, min(4, len(keys)))
		for _, k := range keys[:min(4, len(keys))] {
			parts = append(parts, k+"="+x[k])
		}
		return strings.Join(parts, " ")
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// --- v1 compatibility `machine` noun group ---------------------------------------

func (a *App) cmdMachine() oden.Command {
	runCmd := oden.Command{
		Name:    "run",
		Summary: "run a check on machines",
		Usage:   "<check> [MACHINE...] [--machines LIST] [--all]",
		Handle:  a.handleCheckRun,
	}
	return oden.Command{
		Name:    "machine",
		Summary: "manage machines and run remote checks (v1 noun-verb group)",
		Children: []oden.Command{
			a.cmdList(),
			a.cmdShow(),
			a.cmdAdd(),
			a.cmdSet(),
			a.cmdRemove(),
			a.cmdDiscover(),
			a.cmdPing(),
			a.cmdSSH(),
			a.cmdDF(),
			a.cmdStatus(),
			runCmd,
		},
	}
}

// --- TUI command -----------------------------------------------------------------

func (a *App) cmdTUI() oden.Command {
	return oden.Command{
		Name:    "tui",
		Aliases: []string{"view"},
		Summary: "open the interactive Fleet TUI",
		Usage:   "[--no-status] [--smoke] [--width N] [--height N]",
		Handle: func(c *oden.Ctx) error {
			return a.runTUIFromCLI(c.Context, c.Args)
		},
	}
}

func (a *App) runTUIFromCLI(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("o-fleet tui", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	smoke := fs.Bool("smoke", false, "run headless smoke render check and exit")
	dump := fs.Bool("dump", false, "with --smoke, dump full rendered frame")
	noStatus := fs.Bool("no-status", false, "do not read machines' status on open")
	width := fs.Int("width", 120, "frame width")
	height := fs.Int("height", 30, "frame height")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &oden.ExitError{Code: 2}
	}
	if *smoke {
		return runSmokeWithSize(a.Stdout, *dump, *width, *height)
	}
	return runTUI(a, UIConfig{FetchStatus: !*noStatus})
}
