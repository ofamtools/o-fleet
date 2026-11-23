package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"ofam.dev/ochazuke/config"
	"ofam.dev/ochazuke/core"
	otea "ofam.dev/ochazuke/tea"
	"ofam.dev/ochazuke/ui"
	"ofam.dev/ochazuke/widgets/form"
	"ofam.dev/ochazuke/widgets/input"
	"ofam.dev/ochazuke/widgets/picker"
	"ofam.dev/ochazuke/widgets/table"
)

// Frame, node, and view IDs.
const (
	pageID           = "main"
	nodeGrid         = "grid"
	nodeFilter       = "filter"
	modalPalette     = "palette"
	modalHelp        = "help"
	modalConfirm     = "confirm"
	modalForm        = "form"
	modalCheckPicker = "checkpicker"
	detailText       = "detail.text"
	detailTail       = "detail.tail"

	viewMachines = "machines"
	viewChecks   = "checks"
)

var (
	machineSortKeys  = []string{"name", "up", "load", "disk", "os", "via"}
	checkSortKeys    = []string{"name", "parser", "source"}
	machineGroupKeys = []string{"", "up", "os", "via"}
	checkGroupKeys   = []string{"", "parser", "source"}
	densities        = []string{ui.DensityBalanced, ui.DensityCompact, ui.DensitySpacious}
)

var defaultSettings = map[string]any{
	"matchMode":   "substring",
	"detail":      true,
	"detailRatio": 0.58,
	"stackWidth":  96,
	"density":     "balanced",
}

var modes = []core.Mode{
	{Name: "normal"},
	{Name: "input"},
	{Name: "palette"},
	{Name: "checkpicker"},
	{Name: "help"},
	{Name: "confirm"},
	{Name: "form"},
}

// Page is the Fleet TUI state stored by value in the page frame's Data.
type Page struct {
	View string // viewMachines or viewChecks

	Machines []Machine
	Checks   []Check
	Status   map[string]Status
	Disks    map[string][]Mount
	Pings    map[string]pingResult
	CheckOut map[string][]Result // check name -> last results
	MachOut  map[string]Result   // machine name -> last check result

	Loading bool

	MachineGrid table.Model
	CheckGrid   table.Model

	Query     string
	QueryLine input.Line
	Typing    bool
	Match     table.MatchMode
	FilterErr string

	MachineSort string
	MachineDesc bool
	CheckSort   string
	CheckDesc   bool

	Detail    bool
	Ratio     float64
	DetailOff int
	detailKey string

	ThemeIdx int
	Density  string

	Banner, Tone string
}

func (p Page) clone() Page {
	p.Status = maps.Clone(p.Status)
	p.Disks = maps.Clone(p.Disks)
	p.Pings = maps.Clone(p.Pings)
	p.CheckOut = maps.Clone(p.CheckOut)
	p.MachOut = maps.Clone(p.MachOut)
	p.MachineGrid = p.MachineGrid.Copy()
	p.CheckGrid = p.CheckGrid.Copy()
	p.QueryLine.Text = slices.Clone(p.QueryLine.Text)
	return p
}

func pageOf(s core.State) Page {
	p, _ := s.Pages[pageID].Data.(Page)
	return p
}

func withPage(s core.State, p Page) core.State {
	f := s.Pages[pageID]
	f.Data = p
	s.Pages = maps.Clone(s.Pages)
	s.Pages[pageID] = f
	return s
}

func (p *Page) note(msg string) { p.Banner, p.Tone = msg, "success" }
func (p *Page) info(msg string) { p.Banner, p.Tone = msg, "info" }
func (p *Page) warn(msg string) { p.Banner, p.Tone = msg, "warning" }
func (p *Page) fail(msg string) { p.Banner, p.Tone = msg, "error" }

func (p *Page) curGrid() *table.Model {
	if p.View == viewChecks {
		return &p.CheckGrid
	}
	return &p.MachineGrid
}

var machineColumns = []table.Column{
	{Key: "name", Title: "machine"},
	{Key: "up", Title: "up"},
	{Key: "uptime", Title: "uptime", Align: "right"},
	{Key: "load", Title: "load", Align: "right"},
	{Key: "mem", Title: "mem", Align: "right"},
	{Key: "disk", Title: "disk"},
	{Key: "os", Title: "os"},
	{Key: "via", Title: "via"},
}

var checkColumns = []table.Column{
	{Key: "name", Title: "check"},
	{Key: "parser", Title: "parser"},
	{Key: "source", Title: "source"},
	{Key: "description", Title: "description"},
}

func (p *Page) rebuildMachines() {
	keep, hasKeep := p.focusedMachineName()
	base := make([]table.Row, len(p.Machines))
	for i, m := range p.Machines {
		up, uptime, load, mem, disk := "", "", "", "", ""
		osName := m.OS
		var loadVal float64
		var diskPct int64 = -1
		if st, ok := p.Status[m.Name]; ok {
			if st.Up {
				up = "up"
			} else {
				up = "down"
			}
			uptime = duration(st.UptimeS)
			load = loadText(st)
			loadVal = st.Load1
			mem = memText(st)
			disk = diskCell(st.Disk)
			if st.Disk != nil {
				diskPct = st.Disk.UsePct
			}
			if osName == "" {
				osName = strings.ToLower(st.OS)
			}
		}
		base[i] = table.Row{
			ID:  m.Name,
			Ref: &core.Ref{Kind: "fleet.machine", ID: m.Name},
			Cells: map[string]any{
				"name":      m.Name,
				"up":        up,
				"uptime":    uptime,
				"load":      load,
				"load_num":  loadVal,
				"mem":       mem,
				"disk":      disk,
				"disk_pct":  diskPct,
				"os":        osName,
				"via":       m.Via(),
				"tags":      strings.Join(m.Tags, ", "),
				"tailscale": m.Tailscale,
				"ip":        m.IP,
				"notes":     m.Notes,
			},
		}
	}
	tmp := table.Model{Columns: machineColumns, Rows: base, Query: p.Query, MatchMode: p.Match}
	rows := tmp.Filtered()
	if p.View == viewMachines {
		p.FilterErr = tmp.FilterErr
	}
	if tmp.FilterErr != "" {
		rows = nil
	}
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b table.Row) int {
		c := p.compareMachine(a, b)
		if p.MachineDesc {
			return -c
		}
		return c
	})
	p.MachineGrid.Columns = machineColumns
	p.MachineGrid.Rows = rows
	if hasKeep {
		focusGridRow(&p.MachineGrid, keep)
	}
	p.MachineGrid.Focused()
}

func (p *Page) compareMachine(a, b table.Row) int {
	switch p.MachineSort {
	case "up":
		return strings.Compare(table.Text(a.Cells["up"]), table.Text(b.Cells["up"]))
	case "load":
		fa, _ := a.Cells["load_num"].(float64)
		fb, _ := b.Cells["load_num"].(float64)
		switch {
		case fa < fb:
			return -1
		case fa > fb:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	case "disk":
		da, _ := a.Cells["disk_pct"].(int64)
		db, _ := b.Cells["disk_pct"].(int64)
		switch {
		case da < db:
			return -1
		case da > db:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	case "os":
		return strings.Compare(table.Text(a.Cells["os"]), table.Text(b.Cells["os"]))
	case "via":
		return strings.Compare(table.Text(a.Cells["via"]), table.Text(b.Cells["via"]))
	default:
		return strings.Compare(a.ID, b.ID)
	}
}

func (p *Page) rebuildChecks() {
	keep, hasKeep := p.focusedCheckName()
	base := make([]table.Row, len(p.Checks))
	for i, ch := range p.Checks {
		src := ch.Source
		if src != "default" {
			src = tilde(src)
		}
		base[i] = table.Row{
			ID:  ch.Name,
			Ref: &core.Ref{Kind: "fleet.check", ID: ch.Name},
			Cells: map[string]any{
				"name":        ch.Name,
				"parser":      ch.Parser,
				"source":      src,
				"description": ch.Description,
			},
		}
	}
	tmp := table.Model{Columns: checkColumns, Rows: base, Query: p.Query, MatchMode: p.Match}
	rows := tmp.Filtered()
	if p.View == viewChecks {
		p.FilterErr = tmp.FilterErr
	}
	if tmp.FilterErr != "" {
		rows = nil
	}
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b table.Row) int {
		var c int
		switch p.CheckSort {
		case "parser":
			c = strings.Compare(table.Text(a.Cells["parser"]), table.Text(b.Cells["parser"]))
		case "source":
			c = strings.Compare(table.Text(a.Cells["source"]), table.Text(b.Cells["source"]))
		default:
			c = strings.Compare(a.ID, b.ID)
		}
		if p.CheckDesc {
			return -c
		}
		return c
	})
	p.CheckGrid.Columns = checkColumns
	p.CheckGrid.Rows = rows
	if hasKeep {
		focusGridRow(&p.CheckGrid, keep)
	}
	p.CheckGrid.Focused()
}

func (p *Page) reproject() {
	p.rebuildMachines()
	p.rebuildChecks()
}

func focusGridRow(g *table.Model, id string) bool {
	for i, it := range g.Items() {
		if !it.Header && it.Row.ID == id {
			g.SelectedIdx = i
			g.Focused()
			return true
		}
	}
	return false
}

func (p *Page) focusedMachineName() (string, bool) {
	r, ok := p.MachineGrid.FocusedRow()
	return r.ID, ok
}

func (p *Page) focusedMachine() (Machine, bool) {
	name, ok := p.focusedMachineName()
	if !ok {
		return Machine{}, false
	}
	for _, m := range p.Machines {
		if m.Name == name {
			return m, true
		}
	}
	return Machine{}, false
}

func (p *Page) focusedCheckName() (string, bool) {
	r, ok := p.CheckGrid.FocusedRow()
	return r.ID, ok
}

func (p *Page) focusedCheck() (Check, bool) {
	name, ok := p.focusedCheckName()
	if !ok {
		return Check{}, false
	}
	for _, ch := range p.Checks {
		if ch.Name == name {
			return ch, true
		}
	}
	return Check{}, false
}

// --- UI configuration ------------------------------------------------------------

// UIConfig holds options for building the Fleet TUI.
type UIConfig struct {
	Bindings    []core.Binding
	Theme       *ui.Theme
	Settings    *config.Settings
	FetchStatus bool
	Notes       []string
}

// UI is the immutable configuration shared by engine handlers and views.
type UI struct {
	App         *App
	Km          *core.Keymap
	Bindings    []core.Binding
	Specs       []core.CommandSpec
	Themes      []ui.Theme
	Match       table.MatchMode
	Ratio       float64
	StackW      int
	Detail      bool
	Density     string
	FetchStatus bool
	Notes       []string
}

func newUI(app *App, cfg UIConfig) *UI {
	u := &UI{App: app, FetchStatus: cfg.FetchStatus, Notes: cfg.Notes}
	base := ui.DefaultDarkTheme()
	if cfg.Theme != nil {
		base = *cfg.Theme
	}
	u.Themes = []ui.Theme{base, ui.DefaultLightTheme(), ui.HighContrastDarkTheme()}
	set := cfg.Settings
	if set == nil {
		set, _ = config.LoadSettings(nil, defaultSettings)
	}
	switch m := table.MatchMode(set.String("matchMode", "substring")); m {
	case table.MatchSubstring, table.MatchFuzzy, table.MatchRegex:
		u.Match = m
	default:
		u.Match = table.MatchSubstring
	}
	u.Ratio = min(max(set.Float("detailRatio", 0.58), 0.25), 0.8)
	u.StackW = set.Int("stackWidth", 96)
	u.Detail = set.Bool("detail", true)
	u.Density = set.String("density", ui.DensityBalanced)
	if !slices.Contains(densities, u.Density) {
		u.Density = ui.DensityBalanced
	}
	u.Specs = commandSpecs()
	u.Bindings = config.MergeBindings(defaultBindings(), cfg.Bindings)
	km, err := core.NewKeymap(modes, u.Bindings, u.Specs...)
	if err != nil {
		u.Notes = append(u.Notes, "bindings: "+strings.ReplaceAll(err.Error(), "\n", "; "))
		if km == nil {
			km, _ = core.NewKeymap(modes, defaultBindings(), u.Specs...)
		}
	}
	u.Km = km
	return u
}

func (u *UI) theme(p *Page) ui.Theme {
	t := u.Themes[p.ThemeIdx%len(u.Themes)]
	t.Density = p.Density
	return t
}

// --- commands and bindings -------------------------------------------------------

func commandSpecs() []core.CommandSpec {
	user := func(id, desc string) core.CommandSpec {
		return core.CommandSpec{ID: id, Description: desc, Tags: []string{"user"}}
	}
	internal := func(id, desc string) core.CommandSpec {
		return core.CommandSpec{ID: id, Description: desc}
	}
	specs := []core.CommandSpec{
		user("view.toggle", "Switch between Machines and Checks views"),
		user("view.machines", "Show the Machines view"),
		user("view.checks", "Show the Checks view"),
		user("filter.open", "Filter rows across every column"),
		user("filter.clear", "Clear the active filter"),
		user("filter.mode.cycle", "Cycle filter match mode: substring, fuzzy, regex"),
		user("sort.cycle", "Sort by the next field"),
		user("sort.reverse", "Reverse the sort order"),
		user("group.cycle", "Group rows by the next field"),
		user("group.collapse", "Collapse or expand the focused group"),
		user("detail.toggle", "Show or hide the detail pane"),
		user("detail.scroll.down", "Scroll the detail pane down"),
		user("detail.scroll.up", "Scroll the detail pane up"),
		user("split.grow", "Widen the list next to the detail pane"),
		user("split.shrink", "Narrow the list next to the detail pane"),
		user("split.reset", "Reset the detail split"),
		user("fleet.refresh", "Read status for all machines (async)"),
		user("machine.status", "Read status for the focused machine"),
		user("machine.df", "Read disk mounts (df) for the focused machine"),
		user("machine.ping", "Ping the focused machine via Tailscale or SSH"),
		user("machine.add", "Add a new machine (form)"),
		user("machine.edit", "Edit the focused machine (form)"),
		user("machine.remove", "Remove the focused machine from the registry (asks first)"),
		user("check.run", "Run a check on the focused machine (or all machines in Checks view)"),
		user("theme.cycle", "Cycle theme: dark, light, high contrast"),
		user("density.cycle", "Cycle density: balanced, compact, spacious"),
		user("palette.open", "Open the command palette"),
		user("help.open", "Show active key bindings"),
		user("app.close", "Quit"),

		internal("fleet.reload", "Reload registry and checks from disk"),
		internal("status.done", "Status fetch completed"),
		internal("df.done", "DF fetch completed"),
		internal("ping.done", "Ping completed"),
		internal("check.done", "Check run completed"),
		internal("machine.remove.apply", "Remove machine after confirmation"),
		internal("input.insert", "Type into the filter"),
		internal("input.accept", "Keep the filter and return to the list"),
		internal("input.cancel", "Clear the filter and return to the list"),
		internal("palette.insert", "Type into the palette query"),
		internal("palette.backspace", "Delete the last palette query character"),
		internal("palette.close", "Close the palette"),
		internal("checkpicker.insert", "Type into the check picker query"),
		internal("checkpicker.backspace", "Delete the last check picker query character"),
		internal("checkpicker.close", "Close the check picker"),
		internal(picker.CmdConfirm, "Confirm picker selection"),
		internal(picker.CmdModeCycle, "Cycle picker match mode"),
		internal("help.close", "Close help"),
		internal("confirm.yes", "Confirm action"),
		internal("confirm.no", "Cancel action"),
		internal(form.CmdInsert, "Type into form field"),
		internal(form.CmdBackspace, "Delete last character in form field"),
		internal(form.CmdToggle, "Toggle boolean form field"),
		internal(form.CmdSubmit, "Submit form"),
		internal(form.CmdCancel, "Cancel form"),
	}
	specs = append(specs, core.MotionSpecs()...)
	specs = append(specs, input.ReadlineSpecs()...)
	return specs
}

func bind(mode, keys, cmd, hint string) core.Binding {
	return core.Binding{Mode: mode, Keys: strings.Fields(keys), Command: cmd, Hint: hint}
}

func bindClass(mode, cls, cmd string, args map[string]any, hint string) core.Binding {
	return core.Binding{Mode: mode, Class: cls, Command: cmd, Args: args, Hint: hint}
}

var unusedMotions = []string{
	"motion.left", "motion.right", "motion.start", "motion.end",
	"motion.word.next", "motion.word.prev", "motion.word.end",
	"motion.group.next", "motion.group.prev",
}

func standardMotions(mode string) []core.Binding {
	var out []core.Binding
	for _, bd := range core.StandardBindings(mode) {
		if !slices.Contains(unusedMotions, bd.Command) {
			out = append(out, bd)
		}
	}
	return out
}

func defaultBindings() []core.Binding {
	text := map[string]any{"text": "$text"}
	out := []core.Binding{
		bind("normal", "tab", "view.toggle", "switch view"),
		bind("normal", "1", "view.machines", "machines"),
		bind("normal", "2", "view.checks", "checks"),
		bind("normal", "/", "filter.open", "filter"),
		bind("normal", "esc", "filter.clear", "clear filter"),
		bind("normal", "alt+m", "filter.mode.cycle", "match mode"),
		bind("normal", "o", "sort.cycle", "sort"),
		bind("normal", "O", "sort.reverse", "reverse sort"),
		bind("normal", "g b", "group.cycle", "group"),
		bind("normal", "z a", "group.collapse", "fold group"),
		bind("normal", "enter", "detail.toggle", "detail"),
		bind("normal", "J", "detail.scroll.down", "scroll detail down"),
		bind("normal", "K", "detail.scroll.up", "scroll detail up"),
		bind("normal", ">", "split.grow", "wider list"),
		bind("normal", "<", "split.shrink", "narrower list"),
		bind("normal", "=", "split.reset", "reset split"),
		bind("normal", "R", "fleet.refresh", "status all"),
		bind("normal", "s", "machine.status", "status"),
		bind("normal", "f", "machine.df", "df"),
		bind("normal", "p", "machine.ping", "ping"),
		bind("normal", "x", "check.run", "run check"),
		bind("normal", "a", "machine.add", "add"),
		bind("normal", "e", "machine.edit", "edit"),
		bind("normal", "d d", "machine.remove", "remove"),
		bind("normal", "g t", "theme.cycle", "theme"),
		bind("normal", "g d", "density.cycle", "density"),
		bind("normal", ":", "palette.open", "commands"),
		bind("normal", "?", "help.open", "help"),
		bind("normal", "q", "app.close", "quit"),
	}
	out = append(out, standardMotions("normal")...)

	out = append(out,
		// Filter input mode
		bindClass("input", core.ClassPrintable, "input.insert", text, "type"),
		bindClass("input", core.ClassPaste, "input.insert", text, "paste"),
		bind("input", "backspace", input.CmdBackspace, "delete"),
		bind("input", "enter", "input.accept", "keep filter"),
		bind("input", "esc", "input.cancel", "clear filter"),
		bind("input", "alt+m", "filter.mode.cycle", "match mode"),
		bind("input", "tab", "filter.mode.cycle", "match mode"),
		bind("input", "down", "motion.down", "next row"),
		bind("input", "ctrl+n", "motion.down", "next row"),
		bind("input", "up", "motion.up", "previous row"),
		bind("input", "ctrl+p", "motion.up", "previous row"),

		// Command palette mode
		bindClass("palette", core.ClassPrintable, "palette.insert", text, "type"),
		bindClass("palette", core.ClassPaste, "palette.insert", text, "paste"),
		bind("palette", "backspace", "palette.backspace", "delete"),
		bind("palette", "enter", picker.CmdConfirm, "run"),
		bind("palette", "esc", "palette.close", "close"),
		bind("palette", "alt+m", picker.CmdModeCycle, "match mode"),
		bind("palette", "tab", picker.CmdModeCycle, "match mode"),
		bind("palette", "down", "motion.down", "next"),
		bind("palette", "ctrl+n", "motion.down", "next"),
		bind("palette", "up", "motion.up", "previous"),
		bind("palette", "ctrl+p", "motion.up", "previous"),

		// Check picker mode
		bindClass("checkpicker", core.ClassPrintable, "checkpicker.insert", text, "type"),
		bindClass("checkpicker", core.ClassPaste, "checkpicker.insert", text, "paste"),
		bind("checkpicker", "backspace", "checkpicker.backspace", "delete"),
		bind("checkpicker", "enter", picker.CmdConfirm, "run"),
		bind("checkpicker", "esc", "checkpicker.close", "close"),
		bind("checkpicker", "alt+m", picker.CmdModeCycle, "match mode"),
		bind("checkpicker", "tab", picker.CmdModeCycle, "match mode"),
		bind("checkpicker", "down", "motion.down", "next"),
		bind("checkpicker", "ctrl+n", "motion.down", "next"),
		bind("checkpicker", "up", "motion.up", "previous"),
		bind("checkpicker", "ctrl+p", "motion.up", "previous"),

		// Machine add/edit form mode
		bindClass("form", core.ClassPrintable, form.CmdInsert, text, "type"),
		bindClass("form", core.ClassPaste, form.CmdInsert, text, "paste"),
		bind("form", "backspace", form.CmdBackspace, "delete"),
		bind("form", "tab", "motion.down", "next field"),
		bind("form", "down", "motion.down", "next field"),
		bind("form", "shift+tab", "motion.up", "previous field"),
		bind("form", "up", "motion.up", "previous field"),
		bind("form", "enter", form.CmdSubmit, "save"),
		bind("form", "esc", form.CmdCancel, "cancel"),

		// Confirm modal
		bind("confirm", "y", "confirm.yes", "confirm"),
		bind("confirm", "Y", "confirm.yes", "confirm"),
		bind("confirm", "n", "confirm.no", "cancel"),
		bind("confirm", "N", "confirm.no", "cancel"),
		bind("confirm", "esc", "confirm.no", "cancel"),
		bind("confirm", "q", "confirm.no", "cancel"),

		// Help modal
		bind("help", "esc", "help.close", "close"),
		bind("help", "q", "help.close", "close"),
		bind("help", "?", "help.close", "close"),
	)

	// Attach full Readline bindings on every text/filter/picker/form mode without collisions.
	for _, mode := range []string{"input", "palette", "checkpicker", "form"} {
		taken := map[string]bool{}
		for _, bd := range out {
			if bd.Mode == mode && len(bd.Keys) > 0 {
				taken[strings.Join(bd.Keys, " ")] = true
			}
		}
		for _, rb := range input.ReadlineBindings(mode, "") {
			if k := strings.Join(rb.Keys, " "); !taken[k] {
				taken[k] = true
				out = append(out, rb)
			}
		}
	}

	for _, mode := range []string{"help", "confirm"} {
		out = append(out, standardMotions(mode)...)
	}
	return out
}

// --- engine & handlers -----------------------------------------------------------

type pageFn func(s core.State, p *Page, c core.Command) (core.State, []core.Effect)

func (u *UI) wrap(f pageFn) core.Handler {
	return func(s core.State, c core.Command) core.StepResult {
		p := pageOf(s).clone()
		if c.Actor.Kind != "system" {
			p.Banner, p.Tone = "", ""
		}
		rows := u.geometry(&p, s.Width, s.Height).rows
		p.MachineGrid.PageSize = rows
		p.CheckGrid.PageSize = rows
		s, effects := f(s, &p, c)
		curKey := p.currentDetailKey()
		if !p.Detail {
			p.DetailOff = 0
		} else if curKey != p.detailKey {
			p.detailKey, p.DetailOff = curKey, 0
		}
		return core.Next(withPage(s, p), effects...)
	}
}

func (p *Page) currentDetailKey() string {
	if p.View == viewChecks {
		id, _ := p.focusedCheckName()
		return "check:" + id
	}
	id, _ := p.focusedMachineName()
	return "machine:" + id
}

func setPage(s core.State, mode, focus string) core.State {
	f := s.Pages[pageID]
	f.Mode, f.FocusID = mode, focus
	s.Pages = maps.Clone(s.Pages)
	s.Pages[pageID] = f
	return s
}

func openModal(s core.State, id, mode string, data any) core.State {
	s = closeModal(s, id)
	s.Modals = append(slices.Clone(s.Modals), core.Frame{ID: id, Kind: core.FrameModal, Mode: mode, FocusID: id, Data: data})
	return s
}

func closeModal(s core.State, id string) core.State {
	if i := slices.IndexFunc(s.Modals, func(f core.Frame) bool { return f.ID == id }); i >= 0 {
		s.Modals = slices.Delete(slices.Clone(s.Modals), i, i+1)
	}
	return s
}

func modalData(s core.State, id string) any {
	if i := slices.IndexFunc(s.Modals, func(f core.Frame) bool { return f.ID == id }); i >= 0 {
		return s.Modals[i].Data
	}
	return nil
}

func setModalData(s core.State, id string, data any) core.State {
	if i := slices.IndexFunc(s.Modals, func(f core.Frame) bool { return f.ID == id }); i >= 0 {
		s.Modals = slices.Clone(s.Modals)
		s.Modals[i].Data = data
	}
	return s
}

func dispatch(c core.Command) core.Effect { return core.CustomEffect{Kind: "dispatch", Data: c} }

type confirmData struct {
	Title, Text string
	Off         int
	Action      core.Command
}

type machineForm struct {
	EditingName string // "" when adding, existing machine name when editing
	M           *form.Model
}

type checkPickerData struct {
	Machine string
	M       *picker.Model
}

type dfDone struct {
	Machines []string
	Mounts   []Mount
}

type checkRunDone struct {
	Check   string
	Results []Result
}

func confirmed(c core.Command) bool { v, _ := c.Args["confirmed"].(bool); return v }

func newEngine(u *UI) *core.Engine {
	e := core.NewEngine(u.Km)
	h := func(id string, f pageFn) { e.Handle(id, u.wrap(f)) }
	scoped := func(scope, id string, f pageFn) { e.HandleScope(scope, id, u.wrap(f)) }

	for _, id := range []string{
		"motion.down", "motion.up", "motion.top", "motion.bottom",
		"motion.page.down", "motion.page.up", "motion.half.down", "motion.half.up",
		"motion.block.next", "motion.block.prev",
	} {
		scoped("grid", id, func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
			g := p.curGrid()
			if (c.ID == "motion.bottom" || c.ID == "motion.top") && c.Count > 0 {
				g.SelectedIdx = c.Count - 1
				g.Focused()
				return s, nil
			}
			g.HandleCommand(c)
			return s, nil
		})
		scoped("palette", id, u.paletteCmd)
		scoped("checkpicker", id, u.checkPickerCmd)
		scoped("help", id, u.scrollModal(modalHelp))
		scoped("confirm", id, u.scrollModal(modalConfirm))
		scoped("form", id, u.formCmd)
	}

	// --- view switching
	h("view.toggle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		if p.View == viewMachines {
			p.View = viewChecks
			p.info("Checks view")
		} else {
			p.View = viewMachines
			p.info("Machines view")
		}
		p.reproject()
		return s, nil
	})
	h("view.machines", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.View = viewMachines
		p.reproject()
		return s, nil
	})
	h("view.checks", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.View = viewChecks
		p.reproject()
		return s, nil
	})

	// --- filter
	h("filter.open", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.Typing = true
		p.QueryLine.Sync(p.Query)
		return setPage(s, "input", nodeFilter), nil
	})
	h("filter.mode.cycle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		m := table.Model{MatchMode: p.Match}
		m.CycleMatchMode()
		p.Match = m.MatchMode
		p.reproject()
		p.info("match mode: " + string(p.Match))
		return s, nil
	})
	h("filter.clear", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		if p.Query != "" {
			p.Query = ""
			p.QueryLine.Set("")
			p.reproject()
			p.info("filter cleared")
		}
		return s, nil
	})
	editQuery := func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		p.QueryLine.Sync(p.Query)
		changed := false
		if c.ID == "input.insert" {
			changed = p.QueryLine.Insert(c.Arg("text"))
		} else {
			changed, _ = p.QueryLine.HandleCommand(c)
		}
		if changed {
			p.Query = p.QueryLine.Value()
			p.reproject()
		}
		return s, nil
	}
	h("input.insert", editQuery)
	for _, id := range input.ReadlineCommandIDs() {
		h(id, editQuery)
	}
	h("input.accept", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.Typing = false
		return setPage(s, "normal", nodeGrid), nil
	})
	h("input.cancel", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.Typing, p.Query = false, ""
		p.QueryLine.Set("")
		p.reproject()
		return setPage(s, "normal", nodeGrid), nil
	})

	// --- sort, group, detail, split
	h("sort.cycle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		if p.View == viewChecks {
			i := slices.Index(checkSortKeys, p.CheckSort)
			p.CheckSort = checkSortKeys[(i+1)%len(checkSortKeys)]
			p.CheckDesc = false
		} else {
			i := slices.Index(machineSortKeys, p.MachineSort)
			p.MachineSort = machineSortKeys[(i+1)%len(machineSortKeys)]
			p.MachineDesc = p.MachineSort == "load" || p.MachineSort == "disk"
		}
		p.reproject()
		p.info(sortLabel(p))
		return s, nil
	})
	h("sort.reverse", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		if p.View == viewChecks {
			p.CheckDesc = !p.CheckDesc
		} else {
			p.MachineDesc = !p.MachineDesc
		}
		p.reproject()
		p.info(sortLabel(p))
		return s, nil
	})
	h("group.cycle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		g := p.curGrid()
		keys := machineGroupKeys
		if p.View == viewChecks {
			keys = checkGroupKeys
		}
		i := slices.Index(keys, g.GroupField)
		g.GroupField = keys[(i+1)%len(keys)]
		g.Collapsed = nil
		g.SelectedIdx = 0
		g.Focused()
		if g.GroupField == "" {
			p.info("ungrouped")
		} else {
			p.info("grouped by " + g.GroupField)
		}
		return s, nil
	})
	h("group.collapse", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		g := p.curGrid()
		if g.GroupField == "" {
			p.warn("not grouped — g b groups")
			return s, nil
		}
		g.ToggleGroup()
		return s, nil
	})
	h("detail.toggle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.Detail = !p.Detail
		return s, nil
	})
	scrollDetail := func(dir int) pageFn {
		return func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
			if !p.Detail {
				p.info("detail pane hidden — enter shows it")
				return s, nil
			}
			if _, atEnd := s.Layout.Rects[detailTail]; dir < 0 {
				p.DetailOff = max(p.DetailOff-c.Times(), 0)
			} else if !atEnd {
				p.DetailOff += c.Times()
			}
			return s, nil
		}
	}
	h("detail.scroll.down", scrollDetail(1))
	h("detail.scroll.up", scrollDetail(-1))
	resize := func(d float64) pageFn {
		return func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
			if d == 0 {
				p.Ratio = u.Ratio
			} else {
				p.Ratio = min(max(p.Ratio+d*float64(c.Times()), 0.25), 0.8)
			}
			return s, nil
		}
	}
	h("split.grow", resize(0.05))
	h("split.shrink", resize(-0.05))
	h("split.reset", resize(0))

	// --- appearance
	h("theme.cycle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.ThemeIdx = (p.ThemeIdx + 1) % len(u.Themes)
		th := u.theme(p)
		p.info("theme: " + th.Name)
		return s, []core.Effect{core.CustomEffect{Kind: "theme", Data: th}}
	})
	h("density.cycle", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		i := slices.Index(densities, p.Density)
		p.Density = densities[(i+1)%len(densities)]
		p.info("density: " + p.Density)
		return s, []core.Effect{core.CustomEffect{Kind: "theme", Data: u.theme(p)}}
	})

	// --- reload & remote async actions
	h("fleet.reload", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		u.loadFromDisk(p)
		if u.FetchStatus && len(p.Machines) > 0 {
			return s, []core.Effect{u.statusEffect(p, p.Machines)}
		}
		return s, nil
	})
	h("fleet.refresh", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		u.loadFromDisk(p)
		if len(p.Machines) == 0 {
			p.warn("no machines registered — press a to add one")
			return s, nil
		}
		p.info("reading status for all machines…")
		return s, []core.Effect{u.statusEffect(p, p.Machines)}
	})
	h("machine.status", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		m, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		p.info("reading status for " + m.Name + "…")
		return s, []core.Effect{u.statusEffect(p, []Machine{m})}
	})
	h("status.done", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		p.Loading = false
		if err, _ := c.Args["error"].(error); err != nil {
			p.fail("status: " + err.Error())
			return s, nil
		}
		sts, _ := c.Args["value"].([]Status)
		up, down := 0, 0
		for _, st := range sts {
			p.Status[st.Machine] = st
			if st.Up {
				up++
			} else {
				down++
			}
		}
		p.reproject()
		p.note(fmt.Sprintf("status updated: %d up, %d down", up, down))
		return s, nil
	})
	h("machine.df", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		m, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		p.Loading = true
		p.info("reading df for " + m.Name + "…")
		app := u.App
		return s, []core.Effect{core.AsyncEffect{
			Slot:    "df",
			Command: "df.done",
			Run: func(ctx context.Context) (any, error) {
				mounts, err := app.runDF(ctx, []Machine{m}, false)
				return dfDone{Machines: []string{m.Name}, Mounts: mounts}, err
			},
		}}
	})
	h("df.done", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		p.Loading = false
		if err, _ := c.Args["error"].(error); err != nil {
			p.fail("df: " + err.Error())
			return s, nil
		}
		d, _ := c.Args["value"].(dfDone)
		for _, name := range d.Machines {
			p.Disks[name] = nil
		}
		for _, mt := range d.Mounts {
			p.Disks[mt.Machine] = append(p.Disks[mt.Machine], mt)
		}
		p.note(fmt.Sprintf("df updated (%d mounts)", len(d.Mounts)))
		return s, nil
	})
	h("machine.ping", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		m, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		p.Loading = true
		p.info("pinging " + m.Name + "…")
		app := u.App
		return s, []core.Effect{core.AsyncEffect{
			Slot:    "ping",
			Command: "ping.done",
			Run: func(ctx context.Context) (any, error) {
				res, _, err := app.pingMachines(ctx, []Machine{m}, "", 5*time.Second)
				return res, err
			},
		}}
	})
	h("ping.done", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		p.Loading = false
		if err, _ := c.Args["error"].(error); err != nil {
			p.fail("ping: " + err.Error())
			return s, nil
		}
		res, _ := c.Args["value"].([]pingResult)
		for _, r := range res {
			p.Pings[r.Machine] = r
			if r.OK {
				detail := r.Detail
				if detail == "" {
					detail = r.Via + " ok"
				}
				p.note(fmt.Sprintf("%s: %s (%dms)", r.Machine, detail, r.Millis))
			} else {
				p.fail(fmt.Sprintf("%s: %s", r.Machine, r.Error))
			}
		}
		return s, nil
	})

	// --- check run (direct on Checks view, or picker on Machines view)
	h("check.run", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		if checkName := c.Arg("check"); checkName != "" {
			ms := p.Machines
			if mName := c.Arg("machine"); mName != "" {
				for _, m := range p.Machines {
					if m.Name == mName {
						ms = []Machine{m}
						break
					}
				}
			}
			if len(ms) == 0 {
				p.warn("no machines registered")
				return s, nil
			}
			return s, []core.Effect{u.checkEffect(p, checkName, ms)}
		}
		if p.View == viewChecks {
			ch, ok := p.focusedCheck()
			if !ok {
				p.warn("no check selected")
				return s, nil
			}
			if len(p.Machines) == 0 {
				p.warn("no machines registered")
				return s, nil
			}
			return s, []core.Effect{u.checkEffect(p, ch.Name, p.Machines)}
		}
		m, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		items := make([]picker.Item, 0, len(p.Checks))
		for _, ch := range p.Checks {
			items = append(items, picker.Item{
				ID:       ch.Name,
				Title:    ch.Name,
				Subtitle: fmt.Sprintf("[%s] %s", ch.Parser, ch.Description),
				Keywords: []string{ch.Parser, ch.Description},
			})
		}
		pm := picker.New("Run check on "+m.Name, items)
		pm.Scope = "checkpicker"
		pm.Placeholder = "type check name · enter runs · esc closes"
		pm.MatchMode = picker.MatchMode(p.Match)
		return openModal(s, modalCheckPicker, "checkpicker", checkPickerData{Machine: m.Name, M: pm}), nil
	})
	h("check.done", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		p.Loading = false
		if err, _ := c.Args["error"].(error); err != nil {
			p.fail("check: " + err.Error())
			return s, nil
		}
		d, _ := c.Args["value"].(checkRunDone)
		p.CheckOut[d.Check] = d.Results
		okCount := 0
		for _, r := range d.Results {
			p.MachOut[r.Machine] = r
			if r.OK {
				okCount++
			}
		}
		p.note(fmt.Sprintf("check %s: %d/%d ok", d.Check, okCount, len(d.Results)))
		return s, nil
	})

	// --- machine add / edit forms & remove confirm
	h("machine.add", func(s core.State, _ *Page, _ core.Command) (core.State, []core.Effect) {
		m := newMachineForm("Add machine", Machine{})
		return openModal(s, modalForm, "form", machineForm{M: m}), nil
	})
	h("machine.edit", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		mach, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		m := newMachineForm("Edit "+mach.Name, mach)
		return openModal(s, modalForm, "form", machineForm{EditingName: mach.Name, M: m}), nil
	})
	for _, id := range append([]string{form.CmdInsert, form.CmdBackspace, form.CmdToggle, form.CmdSubmit, form.CmdCancel}, input.ReadlineCommandIDs()...) {
		scoped("form", id, u.formCmd)
	}

	h("machine.remove", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		mach, ok := p.focusedMachine()
		if !ok {
			p.warn("no machine selected")
			return s, nil
		}
		txt := fmt.Sprintf("Remove machine %q (%s) from the registry?\n\nThis edits %s only; nothing remote changes.", mach.Name, mach.Via(), tilde(machinesPath()))
		return openModal(s, modalConfirm, "confirm", confirmData{
			Title:  "Remove machine",
			Text:   txt,
			Action: core.Command{ID: "machine.remove.apply", Args: map[string]any{"name": mach.Name}},
		}), nil
	})
	h("machine.remove.apply", func(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
		if !confirmed(c) {
			p.warn("removing a machine requires confirmation")
			return s, nil
		}
		name := c.Arg("name")
		if _, err := u.App.mutate(func(f *Fleet) (any, error) { return f.remove(name) }); err != nil {
			p.fail(err.Error())
			return s, nil
		}
		delete(p.Status, name)
		delete(p.Disks, name)
		delete(p.Pings, name)
		delete(p.MachOut, name)
		u.loadFromDisk(p)
		p.note("removed " + name)
		return s, nil
	})

	// --- modals
	h("confirm.yes", func(s core.State, _ *Page, _ core.Command) (core.State, []core.Effect) {
		d, ok := modalData(s, modalConfirm).(confirmData)
		if !ok {
			return s, nil
		}
		s = closeModal(s, modalConfirm)
		act := d.Action
		args := maps.Clone(act.Args)
		if args == nil {
			args = map[string]any{}
		}
		args["confirmed"] = true
		act.Args, act.Source, act.Actor = args, "confirm", core.Actor{Kind: "user"}
		return s, []core.Effect{dispatch(act)}
	})
	h("confirm.no", func(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
		p.info("cancelled")
		return closeModal(s, modalConfirm), nil
	})
	h("palette.open", u.paletteOpen)
	for _, id := range append([]string{"palette.insert", "palette.backspace", "palette.close", picker.CmdConfirm, picker.CmdModeCycle}, input.ReadlineCommandIDs()...) {
		scoped("palette", id, u.paletteCmd)
	}
	for _, id := range append([]string{"checkpicker.insert", "checkpicker.backspace", "checkpicker.close", picker.CmdConfirm, picker.CmdModeCycle}, input.ReadlineCommandIDs()...) {
		scoped("checkpicker", id, u.checkPickerCmd)
	}
	h("help.open", func(s core.State, _ *Page, _ core.Command) (core.State, []core.Effect) {
		return openModal(s, modalHelp, "help", 0), nil
	})
	h("help.close", func(s core.State, _ *Page, _ core.Command) (core.State, []core.Effect) {
		return closeModal(s, modalHelp), nil
	})
	h("app.close", func(s core.State, _ *Page, _ core.Command) (core.State, []core.Effect) {
		return s, []core.Effect{core.QuitEffect{}}
	})
	return e
}

func (u *UI) loadFromDisk(p *Page) {
	if f, err := loadFleet(); err == nil {
		p.Machines = f.Machines
	} else {
		p.fail("load machines: " + err.Error())
	}
	if ch, err := loadChecks(); err == nil {
		p.Checks = ch
	} else {
		p.fail("load checks: " + err.Error())
	}
	p.reproject()
}

func (u *UI) statusEffect(p *Page, ms []Machine) core.Effect {
	p.Loading = true
	app := u.App
	list := slices.Clone(ms)
	return core.AsyncEffect{
		Slot:    "status",
		Command: "status.done",
		Run: func(ctx context.Context) (any, error) {
			return app.runStatus(ctx, list)
		},
	}
}

func (u *UI) checkEffect(p *Page, checkName string, ms []Machine) core.Effect {
	p.Loading = true
	p.info(fmt.Sprintf("running %s on %d machine(s)…", checkName, len(ms)))
	app := u.App
	list := slices.Clone(ms)
	return core.AsyncEffect{
		Slot:    "check",
		Command: "check.done",
		Run: func(ctx context.Context) (any, error) {
			res, err := app.runNamedCheck(ctx, checkName, list, false)
			return checkRunDone{Check: checkName, Results: res}, err
		},
	}
}

func sortLabel(p *Page) string {
	field, desc := p.MachineSort, p.MachineDesc
	if p.View == viewChecks {
		field, desc = p.CheckSort, p.CheckDesc
	}
	dir := "asc"
	if desc {
		dir = "desc"
	}
	return "sorted by " + field + " " + dir
}

func (u *UI) scrollModal(id string) pageFn {
	return func(s core.State, _ *Page, c core.Command) (core.State, []core.Effect) {
		page := max(s.Height*70/100-4, 1)
		n := c.Times()
		delta := map[string]int{
			"motion.down": n, "motion.up": -n,
			"motion.page.down": n * page, "motion.page.up": -n * page,
			"motion.half.down": n * page / 2, "motion.half.up": -n * page / 2,
			"motion.top": -1 << 30, "motion.bottom": 1 << 30,
		}[c.ID]
		clampOff := func(off, total int) int { return min(max(off, 0), max(total-page, 0)) }
		switch d := modalData(s, id).(type) {
		case int:
			return setModalData(s, id, clampOff(d+delta, len(u.helpLines()))), nil
		case confirmData:
			d.Off = clampOff(d.Off+delta, strings.Count(d.Text, "\n")+1)
			return setModalData(s, id, d), nil
		}
		return s, nil
	}
}

// --- palette & check picker ------------------------------------------------------

func (u *UI) paletteOpen(s core.State, p *Page, _ core.Command) (core.State, []core.Effect) {
	keys := keysByCommand(u, "normal")
	var items []picker.Item
	for _, spec := range u.Specs {
		if spec.HasTag("user") {
			sub := spec.Description
			if k := keys[spec.ID]; len(k) > 0 {
				sub += "  [" + strings.Join(k, ", ") + "]"
			}
			items = append(items, picker.Item{ID: spec.ID, Title: spec.ID, Subtitle: sub, Keywords: []string{spec.Description}})
		}
	}
	m := picker.New("Commands", items)
	m.Scope = "palette"
	m.Placeholder = "type to filter commands · tab match mode · ctrl+a/e/w/u edit"
	m.MatchMode = picker.MatchMode(p.Match)
	return openModal(s, modalPalette, "palette", m), nil
}

func (u *UI) paletteCmd(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
	old, ok := modalData(s, modalPalette).(*picker.Model)
	if !ok {
		return s, nil
	}
	m := *old
	switch c.ID {
	case "palette.insert":
		m.AppendQuery(c.Arg("text"))
	case "palette.backspace":
		m.BackspaceQuery()
	case "palette.close":
		return closeModal(s, modalPalette), nil
	default:
		m.PageSize = max(s.Height*70/100-4, 1)
		picked, _ := m.HandleCommand(c)
		if picked != nil {
			s = closeModal(s, modalPalette)
			return s, []core.Effect{dispatch(core.Command{ID: picked.ID, Source: "palette", Actor: core.Actor{Kind: "user"}})}
		}
	}
	if m.FilterErr != "" {
		p.warn("regex: " + m.FilterErr)
	}
	return setModalData(s, modalPalette, &m), nil
}

func (u *UI) checkPickerCmd(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
	d, ok := modalData(s, modalCheckPicker).(checkPickerData)
	if !ok || d.M == nil {
		return s, nil
	}
	m := *d.M
	switch c.ID {
	case "checkpicker.insert":
		m.AppendQuery(c.Arg("text"))
	case "checkpicker.backspace":
		m.BackspaceQuery()
	case "checkpicker.close":
		return closeModal(s, modalCheckPicker), nil
	default:
		m.PageSize = max(s.Height*70/100-4, 1)
		picked, _ := m.HandleCommand(c)
		if picked != nil {
			s = closeModal(s, modalCheckPicker)
			return s, []core.Effect{dispatch(core.Command{
				ID:     "check.run",
				Args:   map[string]any{"check": picked.ID, "machine": d.Machine},
				Source: "picker",
				Actor:  core.Actor{Kind: "user"},
			})}
		}
	}
	if m.FilterErr != "" {
		p.warn("regex: " + m.FilterErr)
	}
	d.M = &m
	return setModalData(s, modalCheckPicker, d), nil
}

// --- machine add/edit form -------------------------------------------------------

func newMachineForm(title string, init Machine) *form.Model {
	specs := []core.ParamSpec{
		{Name: "name", Type: core.ParamString, Required: true, Description: "Machine name (letters, digits, ., _, -)"},
		{Name: "ssh", Type: core.ParamString, Description: "SSH alias or destination"},
		{Name: "tailscale", Type: core.ParamString, Description: "Tailscale MagicDNS or HostName"},
		{Name: "ip", Type: core.ParamString, Description: "Tailscale IPv4 address"},
		{Name: "user", Type: core.ParamString, Description: "SSH username"},
		{Name: "local", Type: core.ParamBool, Description: "Run checks locally instead of over SSH"},
		{Name: "os", Type: core.ParamString, Description: "OS (linux, darwin, ...)"},
		{Name: "disk", Type: core.ParamString, Description: "Primary mount for status"},
		{Name: "tags", Type: core.ParamString, Description: "Comma-separated tags"},
		{Name: "notes", Type: core.ParamString, Description: "Notes"},
	}
	vals := map[string]any{
		"name":      init.Name,
		"ssh":       init.SSH,
		"tailscale": init.Tailscale,
		"ip":        init.IP,
		"user":      init.User,
		"local":     init.Local,
		"os":        init.OS,
		"disk":      init.Disk,
		"tags":      strings.Join(init.Tags, ", "),
		"notes":     init.Notes,
	}
	m := form.New(title, specs, vals)
	m.SubmitLabel = "Save"
	m.Editing = true
	return m
}

func (u *UI) formCmd(s core.State, p *Page, c core.Command) (core.State, []core.Effect) {
	mf, ok := modalData(s, modalForm).(machineForm)
	if !ok || mf.M == nil {
		return s, nil
	}
	m := *mf.M
	m.Values = maps.Clone(mf.M.Values)
	m.Errors = maps.Clone(mf.M.Errors)
	mf.M = &m

	if c.ID == form.CmdInsert && c.Arg("text") == " " && m.KindAt(m.ActiveIdx) == form.KindBool {
		c = core.Command{ID: form.CmdToggle}
	}
	res, _ := m.HandleCommand(c)
	if c.ID == "motion.down" || c.ID == "motion.up" {
		m.Editing = m.Editable()
		m.HandleCommand(core.Command{ID: form.CmdEdit})
	}
	switch {
	case res.Cancelled:
		p.info("cancelled")
		return closeModal(s, modalForm), nil
	case res.Submitted:
		strVal := func(k string) string {
			v := strings.TrimSpace(fmt.Sprint(res.Values[k]))
			if v == "<nil>" {
				return ""
			}
			return v
		}
		localVal, _ := res.Values["local"].(bool)
		mach := Machine{
			Name:      strVal("name"),
			SSH:       strVal("ssh"),
			Tailscale: strVal("tailscale"),
			IP:        strVal("ip"),
			User:      strVal("user"),
			Local:     localVal,
			OS:        strVal("os"),
			Disk:      strVal("disk"),
			Tags:      splitList(strVal("tags")),
			Notes:     strVal("notes"),
		}
		if err := checkName(mach.Name); err != nil {
			m.Errors["name"] = err.Error()
			p.fail(err.Error())
			return setModalData(s, modalForm, mf), nil
		}
		_, err := u.App.mutate(func(f *Fleet) (any, error) {
			if mf.EditingName == "" {
				return mach, f.add(mach)
			}
			i := f.index(mf.EditingName)
			if i < 0 {
				return nil, fmt.Errorf("no machine %q", mf.EditingName)
			}
			if mach.Name != mf.EditingName {
				if err := f.rename(mf.EditingName, mach.Name); err != nil {
					return nil, err
				}
				i = f.index(mach.Name)
			}
			f.Machines[i] = mach
			return mach, nil
		})
		if err != nil {
			p.fail(err.Error())
			return setModalData(s, modalForm, mf), nil
		}
		if mf.EditingName != "" && mf.EditingName != mach.Name {
			if st, ok := p.Status[mf.EditingName]; ok {
				delete(p.Status, mf.EditingName)
				st.Machine = mach.Name
				p.Status[mach.Name] = st
			}
		}
		u.loadFromDisk(p)
		focusGridRow(&p.MachineGrid, mach.Name)
		if mf.EditingName == "" {
			p.note("added " + mach.Name)
		} else {
			p.note("updated " + mach.Name)
		}
		return closeModal(s, modalForm), nil
	case len(res.ErrorFields) > 0:
		var msgs []string
		for _, name := range res.ErrorFields {
			msgs = append(msgs, name+": "+m.Errors[name])
		}
		p.fail("not saved — " + strings.Join(msgs, "; "))
	}
	return setModalData(s, modalForm, mf), nil
}

// --- shell construction ----------------------------------------------------------

func newShell(u *UI) (*otea.Shell, tea.Cmd) {
	p := Page{
		View:        viewMachines,
		Status:      map[string]Status{},
		Disks:       map[string][]Mount{},
		Pings:       map[string]pingResult{},
		CheckOut:    map[string][]Result{},
		MachOut:     map[string]Result{},
		Match:       u.Match,
		Ratio:       u.Ratio,
		Detail:      u.Detail,
		Density:     u.Density,
		MachineSort: "name",
		CheckSort:   "name",
	}
	p.MachineGrid = *table.New(machineColumns, nil)
	p.CheckGrid = *table.New(checkColumns, nil)
	u.loadFromDisk(&p)
	if len(u.Notes) > 0 {
		p.warn(strings.Join(u.Notes, " · "))
	}
	initial := core.NewState(core.Frame{ID: pageID, FocusID: nodeGrid, Mode: "normal", Data: p})
	sh := otea.New(newEngine(u), initial, u.view, u.theme(&p))
	sh.OnPassThrough = func(e core.PassToWidgetEffect) tea.Cmd {
		if e.Mouse == nil || e.NodeID != nodeGrid {
			return nil
		}
		id := map[string]string{"wheeldown": "motion.down", "wheelup": "motion.up"}[e.Mouse.Button]
		if id == "" {
			return nil
		}
		return func() tea.Msg { return core.CommandEvent{Command: core.Command{ID: id, Count: 3, Source: "mouse"}} }
	}
	sh.OnCustom = func(e core.CustomEffect) tea.Cmd {
		switch d := e.Data.(type) {
		case core.Command:
			if e.Kind == "dispatch" {
				return func() tea.Msg { return core.CommandEvent{Command: d} }
			}
		case ui.Theme:
			sh.Theme = d
		}
		return nil
	}
	var cmd tea.Cmd
	if u.FetchStatus && len(p.Machines) > 0 {
		_, cmd = sh.Update(core.CommandEvent{Command: core.Command{
			ID:     "fleet.refresh",
			Source: "startup",
			Actor:  core.Actor{Kind: "system"},
		}})
	}
	return sh, cmd
}

type startup struct {
	*otea.Shell
	cmd tea.Cmd
}

func (s startup) Init() tea.Cmd { return s.cmd }

func runTUI(a *App, cfg UIConfig) error {
	sh, cmd := newShell(newUI(a, cfg))
	_, err := tea.NewProgram(startup{sh, cmd}).Run()
	if errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}
