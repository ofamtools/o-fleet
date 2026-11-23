package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ofam.dev/ochazuke/core"
	"ofam.dev/ochazuke/ui"
	"ofam.dev/ochazuke/widgets/markdown"
	"ofam.dev/ochazuke/widgets/picker"
	"ofam.dev/ochazuke/widgets/table"
)

type geom struct {
	tableW, tableH, rows int
	side                 bool
}

func (u *UI) geometry(p *Page, w, h int) geom {
	if w <= 0 || h <= 0 {
		w, h = 120, 30
	}
	body := h - 3
	if p.Typing {
		body--
	}
	body = max(body, 3)
	g := geom{tableW: w, tableH: body}
	if p.Detail {
		if w >= u.StackW {
			g.side = true
			g.tableW = int(math.Round(float64(max(0, w-1)) * p.Ratio))
		} else {
			g.tableH = int(math.Round(float64(max(0, body-1)) * p.Ratio))
		}
	}
	g.rows = max(g.tableH-2, 1)
	return g
}

func textW(s string) int { return utf8.RuneCountInString(s) }

func textNode(t, tone string) ui.ViewNode {
	return ui.ViewNode{Kind: ui.KindText, Tone: tone, Props: map[string]any{"text": t}}
}

func clip(s string, w int) string {
	if r := []rune(s); w > 1 && len(r) > w {
		return string(r[:w-1]) + "…"
	}
	return s
}

func (u *UI) view(s core.State) ui.ViewNode {
	p := pageOf(s)
	w := s.Width
	if w <= 0 {
		w = 120
	}
	g := u.geometry(&p, s.Width, s.Height)

	var grid table.Model
	var sortField string
	var sortDesc bool
	var baseCols []table.Column
	var listTitle string
	if p.View == viewChecks {
		grid = p.CheckGrid.Copy()
		sortField, sortDesc = p.CheckSort, p.CheckDesc
		baseCols = checkColumns
		listTitle = fmt.Sprintf("Checks %d", len(p.Checks))
	} else {
		grid = p.MachineGrid.Copy()
		sortField, sortDesc = p.MachineSort, p.MachineDesc
		baseCols = machineColumns
		listTitle = fmt.Sprintf("Machines %d", len(p.Machines))
	}
	grid.PageSize = g.rows
	grid.Columns = make([]table.Column, len(baseCols))
	for i, c := range baseCols {
		if c.Key == sortField {
			if sortDesc {
				c.Title += " ▼"
			} else {
				c.Title += " ▲"
			}
		}
		grid.Columns[i] = c
	}

	body := grid.View(nodeGrid)
	body.Title = listTitle
	if p.Detail {
		split := ui.ViewNode{ID: "body", Kind: ui.KindSplit, Ratio: p.Ratio, Gap: 1, Props: map[string]any{"axis": "horizontal"}}
		if !g.side {
			split.Props["axis"] = "vertical"
		}
		split.Children = []ui.ViewNode{body, u.detailNode(&p, &grid)}
		body = split
	}

	children := []ui.ViewNode{u.titleLine(&p, w), body}
	if p.Typing {
		children = append(children, p.inputNode())
	}
	children = append(children, p.infoLine(s, &grid, w), statusLine(&p, w))

	root := ui.ViewNode{ID: "root", Kind: ui.KindVStack, Children: []ui.ViewNode{
		{ID: "page", Kind: ui.KindVStack, Scope: "grid", Children: children},
	}}
	for _, m := range s.Modals {
		root.Children = append(root.Children, u.modalView(s, m))
	}
	return root
}

func (u *UI) titleLine(p *Page, w int) ui.ViewNode {
	up, down := 0, 0
	for _, m := range p.Machines {
		if st, ok := p.Status[m.Name]; ok {
			if st.Up {
				up++
			} else {
				down++
			}
		}
	}
	tabLabel := "[1 Machines]  2 Checks"
	if p.View == viewChecks {
		tabLabel = " 1 Machines  [2 Checks]"
	}
	parts := []string{" o-fleet", tabLabel, fmt.Sprintf("%d machines", len(p.Machines))}
	if up+down > 0 {
		parts = append(parts, fmt.Sprintf("%d up, %d down", up, down))
	}
	if p.Loading {
		parts = append(parts, "asking…")
	}
	parts = append(parts, tilde(machinesPath()))
	return textNode(clip(strings.Join(parts, " · "), w), "title")
}

func (p *Page) inputNode() ui.ViewNode {
	line := p.QueryLine
	line.Sync(p.Query)
	return ui.ViewNode{
		ID:        nodeFilter,
		Kind:      ui.KindInput,
		Focusable: true,
		Title:     "/ filter [" + string(p.Match) + "]",
		Props: map[string]any{
			"value":       p.Query,
			"cursor":      line.Cursor,
			"placeholder": "type to filter · enter keeps · esc clears · tab match mode · ctrl+a/e/w/u edit",
		},
	}
}

func (p *Page) infoLine(s core.State, grid *table.Model, w int) ui.ViewNode {
	var parts []string
	items := grid.Items()
	total := len(p.Machines)
	if p.View == viewChecks {
		total = len(p.Checks)
	}
	pos := "no rows"
	if len(items) > 0 {
		pos = fmt.Sprintf("row %d/%d", grid.SelectedIdx+1, len(items))
	}
	if len(grid.Rows) != total {
		pos += fmt.Sprintf(" (%d of %d match)", len(grid.Rows), total)
	}
	parts = append(parts, pos, sortLabel(p))
	tone := "muted"
	if p.Query != "" || p.Typing {
		parts = append(parts, fmt.Sprintf("filter %s %q", p.Match, p.Query))
	}
	if p.FilterErr != "" {
		parts = append(parts, "regex error: "+p.FilterErr)
		tone = "error"
	}
	if grid.GroupField != "" {
		parts = append(parts, "grouped by "+grid.GroupField)
	}
	if in := s.Input; in.Count != nil || len(in.Prefix) > 0 {
		pre := strings.Join(in.Prefix, " ")
		if in.Count != nil {
			pre = strconv.Itoa(*in.Count) + " " + pre
		}
		parts = append(parts, "pending "+strings.TrimSpace(pre))
	}
	return textNode(clip(" "+strings.Join(parts, " · "), w), tone)
}

func statusLine(p *Page, w int) ui.ViewNode {
	if p.Banner != "" {
		return textNode(clip(" "+strings.ReplaceAll(p.Banner, "\n", " "), w), p.Tone)
	}
	hint := " ? help · : commands · tab view · / filter · o/O sort · g b group · R status all · s status · f df · p ping · x check · a add · e edit · d d remove · q quit"
	return textNode(clip(hint, w), "muted")
}

func (u *UI) detailNode(p *Page, grid *table.Model) ui.ViewNode {
	title := "Detail"
	it, ok := grid.Focused()
	var mdSource string
	switch {
	case !ok && p.View == viewMachines:
		mdSource = "No machines registered.\n\nPress `a` to add a machine, or run:\n\n```sh\no-fleet add NAME --ssh ALIAS\no-fleet discover --apply\n```"
	case !ok:
		mdSource = "No checks loaded."
	case it.Header:
		title = "Group"
		mdSource = fmt.Sprintf("### %s = %s\n\n%d item(s) · `z a` folds/expands group", grid.GroupField, it.Group, it.Count)
	case p.View == viewChecks:
		if ch, found := p.focusedCheck(); found {
			title = "Check · " + ch.Name
			mdSource = checkDetailMarkdown(ch, p.CheckOut[ch.Name])
		}
	default:
		if m, found := p.focusedMachine(); found {
			title = "Machine · " + m.Name
			mdSource = machineDetailMarkdown(m, p)
		}
	}

	md := markdown.New(title, mdSource)
	md.Offset = p.DetailOff
	mdNode := ui.ViewNode{
		ID:    detailText,
		Kind:  ui.KindMarkdown,
		Props: map[string]any{"markdown": window(md.Source, p.DetailOff)},
	}
	tail := textNode(" ", "text")
	tail.ID = detailTail
	return ui.ViewNode{
		ID:    "detail",
		Kind:  ui.KindPanel,
		Title: title,
		Children: []ui.ViewNode{
			{ID: "detail.scroll", Kind: ui.KindScroll, Props: map[string]any{"offset": p.DetailOff}, Children: []ui.ViewNode{mdNode, tail}},
		},
	}
}

func machineDetailMarkdown(m Machine, p *Page) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n", m.Name)
	fmt.Fprintf(&b, "- **via**: `%s`\n", m.Via())
	if m.Tailscale != "" || m.IP != "" {
		fmt.Fprintf(&b, "- **tailnet**: %s\n", strings.TrimSpace(m.Tailscale+" "+m.IP))
	}
	if m.OS != "" {
		fmt.Fprintf(&b, "- **os**: %s\n", m.OS)
	}
	if len(m.Tags) > 0 {
		fmt.Fprintf(&b, "- **tags**: %s\n", strings.Join(m.Tags, ", "))
	}
	if m.Notes != "" {
		fmt.Fprintf(&b, "- **notes**: %s\n", m.Notes)
	}

	b.WriteString("\n### Status\n\n")
	if st, ok := p.Status[m.Name]; ok {
		if !st.Up {
			fmt.Fprintf(&b, "**down**: %s\n", st.Error)
		} else {
			if sys := strings.TrimSpace(st.OS + " " + st.Kernel + " " + st.Arch); sys != "" {
				fmt.Fprintf(&b, "- **system**: %s\n", sys)
			}
			if up := duration(st.UptimeS); up != "" {
				fmt.Fprintf(&b, "- **uptime**: %s\n", up)
			}
			fmt.Fprintf(&b, "- **load**: %.2f %.2f %.2f (%d cpus)\n", st.Load1, st.Load5, st.Load15, st.CPUs)
			if mem := memText(st); mem != "" {
				fmt.Fprintf(&b, "- **memory**: %s used\n", mem)
			}
			if d := diskText(st.Disk); d != "" {
				fmt.Fprintf(&b, "- **disk**: %s\n", d)
			}
			if st.Error != "" {
				fmt.Fprintf(&b, "- **error**: %s\n", st.Error)
			}
		}
	} else {
		b.WriteString("_not read yet — press `s` for this machine or `R` for all_\n")
	}

	if pr, ok := p.Pings[m.Name]; ok {
		b.WriteString("\n### Last Ping\n\n")
		if pr.OK {
			fmt.Fprintf(&b, "- **ok** via %s (%dms): %s\n", pr.Via, pr.Millis, pr.Detail)
		} else {
			fmt.Fprintf(&b, "- **failed** via %s (%dms): %s\n", pr.Via, pr.Millis, pr.Error)
		}
	}

	if mounts := p.Disks[m.Name]; len(mounts) > 0 {
		b.WriteString("\n### Mounts\n\n")
		b.WriteString("| Mount | Free | Used | Size | Use% |\n|---|---:|---:|---:|---:|\n")
		for _, mt := range mounts {
			if mt.Error != "" {
				fmt.Fprintf(&b, "| - | error: %s | | | |\n", mt.Error)
				continue
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %d%% |\n", mt.Mount, human(mt.Avail), human(mt.Used), human(mt.Size), mt.UsePct)
		}
	}

	if res, ok := p.MachOut[m.Name]; ok {
		fmt.Fprintf(&b, "\n### Last Check: `%s`\n\n", res.Check)
		if !res.OK {
			fmt.Fprintf(&b, "**error**: %s\n", res.Error)
		} else {
			b.WriteString("```text\n")
			b.WriteString(formatResultBlock(res))
			b.WriteString("\n```\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func checkDetailMarkdown(ch Check, results []Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n", ch.Name)
	if ch.Description != "" {
		fmt.Fprintf(&b, "%s\n\n", ch.Description)
	}
	fmt.Fprintf(&b, "- **parser**: `%s`\n", ch.Parser)
	fmt.Fprintf(&b, "- **source**: `%s`\n", ch.Source)
	if ch.Timeout != "" {
		fmt.Fprintf(&b, "- **timeout**: `%s`\n", ch.Timeout)
	}
	if ch.Sort != "" {
		fmt.Fprintf(&b, "- **sort**: `%s`\n", ch.Sort)
	}
	if ch.Dedupe != "" {
		fmt.Fprintf(&b, "- **dedupe**: `%s`\n", ch.Dedupe)
	}
	b.WriteString("\n### Script\n\n```sh\n")
	b.WriteString(strings.TrimRight(ch.RemoteScript(), "\n"))
	b.WriteString("\n```\n")

	if len(results) > 0 {
		b.WriteString("\n### Last Run\n\n")
		for _, r := range results {
			if !r.OK {
				fmt.Fprintf(&b, "- **%s** (%dms): error: %s\n", r.Machine, r.Millis, r.Error)
			} else {
				fmt.Fprintf(&b, "- **%s** (%dms): %s\n", r.Machine, r.Millis, summarizeResultValue(r.Value))
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatResultBlock(r Result) string {
	if strings.TrimSpace(r.Raw) != "" {
		return strings.TrimRight(r.Raw, "\n")
	}
	b, _ := json.MarshalIndent(r.Value, "", "  ")
	return string(b)
}

func window(textBody string, off int) string {
	lines := strings.Split(textBody, "\n")
	off = min(max(off, 0), len(lines))
	return strings.Join(lines[off:], "\n")
}

func (u *UI) modalView(_ core.State, f core.Frame) ui.ViewNode {
	switch f.ID {
	case modalPalette:
		m, _ := f.Data.(*picker.Model)
		if m == nil {
			break
		}
		return ui.ViewNode{
			ID: "palette.overlay", Kind: ui.KindOverlay, Scope: "palette",
			Title: "Command palette · " + string(m.MatchMode),
			Props: map[string]any{"widthPct": 70, "heightPct": 70},
			Children: []ui.ViewNode{
				m.View(modalPalette),
				textNode("enter runs · esc closes · tab match mode · ↑↓ move · ctrl+a/e/w/u edit", "muted"),
			},
		}
	case modalCheckPicker:
		d, _ := f.Data.(checkPickerData)
		if d.M == nil {
			break
		}
		return ui.ViewNode{
			ID: "checkpicker.overlay", Kind: ui.KindOverlay, Scope: "checkpicker",
			Title: "Run check on " + d.Machine + " · " + string(d.M.MatchMode),
			Props: map[string]any{"widthPct": 70, "heightPct": 70},
			Children: []ui.ViewNode{
				d.M.View(modalCheckPicker),
				textNode("enter runs · esc closes · tab match mode · ↑↓ move · ctrl+a/e/w/u edit", "muted"),
			},
		}
	case modalHelp:
		off, _ := f.Data.(int)
		return ui.ViewNode{
			ID: modalHelp, Kind: ui.KindOverlay, Scope: "help", Focusable: true,
			Title:    "Help · active key bindings",
			Props:    map[string]any{"widthPct": 80, "heightPct": 85},
			Children: []ui.ViewNode{textNode(window(strings.Join(u.helpLines(), "\n"), off), "text")},
		}
	case modalConfirm:
		d, _ := f.Data.(confirmData)
		return ui.ViewNode{
			ID: modalConfirm, Kind: ui.KindOverlay, Scope: "confirm", Focusable: true,
			Title: d.Title,
			Props: map[string]any{"widthPct": 65, "heightPct": 50},
			Children: []ui.ViewNode{
				textNode(window(d.Text, d.Off), "text"),
				textNode("y confirms · n / esc cancels", "warning"),
			},
		}
	case modalForm:
		mf, ok := f.Data.(machineForm)
		if !ok || mf.M == nil {
			break
		}
		kids := []ui.ViewNode{mf.M.View(modalForm)}
		for _, sp := range mf.M.Specs {
			if e := mf.M.Errors[sp.Name]; e != "" {
				kids = append(kids, textNode(sp.Name+": "+e, "error"))
			}
		}
		kids = append(kids, textNode("type to edit (ctrl+a/e/w/u) · space toggles bool · tab/↑↓ field · enter saves · esc cancels", "muted"))
		return ui.ViewNode{
			ID: modalForm, Kind: ui.KindOverlay, Scope: "form", Focusable: true,
			Title:    mf.M.Title,
			Props:    map[string]any{"widthPct": 72, "heightPct": 82},
			Children: kids,
		}
	}
	return textNode("", "muted")
}

// --- help generation -------------------------------------------------------------

func keysByCommand(u *UI, mode string) map[string][]string {
	out := map[string][]string{}
	for _, bd := range u.Bindings {
		if bd.Mode != mode || bd.Hidden || bd.Unbind || len(bd.Keys) == 0 {
			continue
		}
		k := strings.Join(bd.Keys, " ")
		if !slices.Contains(out[bd.Command], k) {
			out[bd.Command] = append(out[bd.Command], k)
		}
	}
	return out
}

func (u *UI) helpLines() []string {
	desc := map[string]string{}
	for _, sp := range u.Specs {
		desc[sp.ID] = sp.Description
	}
	keys := keysByCommand(u, "normal")
	var lines []string
	lines = append(lines, "o-fleet — active key bindings (j/k scroll · esc/q/? close)", "")
	for _, sp := range u.Specs {
		if !sp.HasTag("user") {
			continue
		}
		ks := strings.Join(keys[sp.ID], ", ")
		lines = append(lines, fmt.Sprintf("  %-14s  %-22s  %s", ks, sp.ID, desc[sp.ID]))
	}
	lines = append(lines, "", "Text / Filter / Form / Picker Readline keys:",
		"  ctrl+a / ctrl+e   line start / end",
		"  alt+b  / alt+f    word left / right",
		"  ctrl+w / ctrl+u   kill word / line backward",
		"  ctrl+k / ctrl+y   kill line forward / yank")
	return lines
}
