package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/Tosccony/keel/internal/mariadb"
	"github.com/Tosccony/keel/internal/setup"
)

func newTestUI(t *testing.T) (*ui, fyne.Window) {
	t.Helper()
	return newThemedTestUI(t, keelTheme{})
}

func newThemedTestUI(t *testing.T, th fyne.Theme) (*ui, fyne.Window) {
	t.Helper()
	a := test.NewTempApp(t)
	a.Settings().SetTheme(th)
	dir := t.TempDir()
	server := &mariadb.Server{DataDir: filepath.Join(dir, "data"), Port: 3307, LogFile: filepath.Join(dir, "log")}
	w := test.NewTempWindow(t, nil)
	u := newUI(w, server)
	u.recheck = func() {}
	u.later = func(time.Duration, func()) {}
	w.SetContent(u.content())
	w.Resize(fyne.NewSize(820, 720))
	return u, w
}

func TestRowFollowsServerState(t *testing.T) {
	u, _ := newTestUI(t)
	if u.status.Text != "Stopped" || u.action.Text != "Start" {
		t.Fatalf("new window shows %q / %q, want Stopped / Start", u.status.Text, u.action.Text)
	}

	u.applyCheck(4242, false, "running")
	if u.status.Text != "Running" || u.action.Text != "Stop" || !strings.Contains(u.detail.Text, "PID 4242") {
		t.Errorf("after finding PID 4242: %q / %q / %q", u.status.Text, u.action.Text, u.detail.Text)
	}

	u.showBusy("Stopping…")
	if !u.action.Disabled() || !u.spinner.Visible() {
		t.Error("the button should be disabled and the spinner shown while stopping")
	}

	u.applyCheck(0, true, "")
	if u.status.Text != "Stopped" || u.action.Disabled() || u.spinner.Visible() {
		t.Errorf("after the server disappeared: %q, disabled=%v, spinner=%v",
			u.status.Text, u.action.Disabled(), u.spinner.Visible())
	}
	if lines := u.logLines(); len(lines) != 2 {
		t.Errorf("expected 2 log lines (outside start, outside stop), got %d: %q", len(lines), lines)
	}
}

func TestBusyIgnoresBackgroundChecks(t *testing.T) {
	u, _ := newTestUI(t)
	u.busy = true
	u.showBusy("Starting…")
	u.applyCheck(4242, false, "")
	if u.status.Text != "Starting…" {
		t.Errorf("a background check overwrote the busy state: %q", u.status.Text)
	}
}

func TestShutdownStatusIsShown(t *testing.T) {
	u, _ := newTestUI(t)

	u.applyCheck(0, true, "")
	if !u.shutdown.Visible() || !strings.Contains(u.shutdown.Text, "clean") || u.banner.Visible() {
		t.Errorf("clean: status bar %q (shown %v), banner shown %v", u.shutdown.Text, u.shutdown.Visible(), u.banner.Visible())
	}

	u.applyCheck(0, false, "MariaDB was force-stopped.")
	if !u.banner.Visible() || !strings.Contains(u.bannerText.Text, "force-stopped") || u.shutdown.Visible() {
		t.Errorf("unclean: banner %q (shown %v), status bar shown %v", u.bannerText.Text, u.banner.Visible(), u.shutdown.Visible())
	}
	u.applyCheck(0, false, "MariaDB was force-stopped.") // same reason again
	if n := countContaining(u.logLines(), "next start will check MariaDB"); n != 1 {
		t.Errorf("the unclean reason was logged %d times, want once: %q", n, u.logLines())
	}

	u.applyCheck(99, false, "running")
	if u.banner.Visible() || u.shutdown.Visible() {
		t.Error("while running, neither the banner nor the last-shutdown line should show")
	}
}

func TestOutsideStopIsLoggedByKind(t *testing.T) {
	u, _ := newTestUI(t)
	u.applyCheck(10, false, "")
	u.applyCheck(0, false, "MariaDB was still running when it went away.")
	if countContaining(u.logLines(), "stopped without Keel asking") != 1 {
		t.Errorf("a crash should be logged as an unexpected stop: %q", u.logLines())
	}
	if u.entries[1].lvl != warn {
		t.Errorf("an unexpected stop should be marked as a warning, got level %d", u.entries[1].lvl)
	}

	u.applyCheck(11, false, "")
	u.applyCheck(0, true, "")
	if countContaining(u.logLines(), "stopped outside this window") != 1 {
		t.Errorf("a clean stop from elsewhere should be logged plainly: %q", u.logLines())
	}
}

func TestRecoveryDialogsDontPanic(t *testing.T) {
	u, _ := newTestUI(t)
	var problems []mariadb.TableProblem
	for i := 0; i < 12; i++ {
		problems = append(problems, mariadb.TableProblem{Table: "shop.t", Message: "crashed"})
	}
	for _, rec := range []*mariadb.Recovery{
		{Reason: "MariaDB was force-stopped.", Snapshot: "/backups/pre-recovery-x", Checked: 31},
		{Reason: "No record.", Checked: 31, Problems: problems},
		{Reason: "No record.", CheckErr: errors.New("connection lost")},
	} {
		u.showRecovery(rec)
	}
	u.confirmStartWithoutCopy(errors.New("mariadb: couldn't save a copy of the data folder (not enough free space)"))
}

func TestLogIsCapped(t *testing.T) {
	u, _ := newTestUI(t)
	for i := 0; i < maxLogLines+logTrim+1; i++ {
		u.log(info, "line")
	}
	if n := len(u.entries); n != maxLogLines {
		t.Errorf("log has %d lines, want %d", n, maxLogLines)
	}
}

// A message of several lines, like a start error quoting a log, takes one
// row of the activity log like any other, so it can't spill over the rows
// after it (issue #2). Clicking it shows all of it, and Copy copies all
// of it.
func TestLongLogEntryKeepsToItsRow(t *testing.T) {
	u, w := newTestUI(t)
	first := "Couldn't start Web server: Apache didn't start: nothing answered on port 80"
	full := first + "\nlast lines of apache-error.log:\n[mpm_winnt:notice] Child: Starting 64 worker threads."
	u.log(bad, full)

	row := u.logList.CreateItem()
	rowHeight := row.MinSize().Height
	u.logList.UpdateItem(0, row)
	if h := row.MinSize().Height; h > rowHeight {
		t.Errorf("the entry needs %.0f high in a row %.0f high, so it spills over the next rows", h, rowHeight)
	}
	shown := row.(*fyne.Container).Objects[1].(*widget.Label).Text
	if strings.Contains(shown, "\n") || !strings.HasPrefix(shown, first) {
		t.Errorf("the row shows %q", shown)
	}

	u.logList.Select(0)
	d := w.Canvas().Overlays().Top()
	if d == nil {
		t.Fatal("clicking the entry showed nothing")
	}
	var text []string
	for _, l := range labelsIn(d) {
		text = append(text, l.Text)
	}
	if !strings.Contains(strings.Join(text, "\n"), "Child: Starting 64 worker threads.") {
		t.Errorf("the details don't show the whole entry: %q", text)
	}

	u.copyActivity()
	if got := fyne.CurrentApp().Clipboard().Content(); !strings.Contains(got, full) {
		t.Errorf("Copy left out part of the entry: %q", got)
	}
}

// labelsIn returns the labels in o and everything inside it.
func labelsIn(o fyne.CanvasObject) []*widget.Label {
	var out []*widget.Label
	switch v := o.(type) {
	case *widget.Label:
		return []*widget.Label{v}
	case *fyne.Container:
		for _, c := range v.Objects {
			out = append(out, labelsIn(c)...)
		}
	case fyne.Widget:
		for _, c := range test.WidgetRenderer(v).Objects() {
			out = append(out, labelsIn(c)...)
		}
	}
	return out
}

func TestCopyActivity(t *testing.T) {
	u, _ := newTestUI(t)
	u.log(info, "first")
	u.log(bad, "second")
	u.copyActivity()
	got := fyne.CurrentApp().Clipboard().Content()
	if !strings.Contains(got, "first") || !strings.Contains(got, "second") || strings.Count(got, "\n") != 1 {
		t.Errorf("clipboard = %q", got)
	}
	if u.copyLog.Text != "Copied" {
		t.Errorf("button says %q after copying", u.copyLog.Text)
	}
}

func TestProgressLevel(t *testing.T) {
	for msg, want := range map[string]level{
		"Starting MariaDB on port 3307.":                              info,
		"Saving a copy of the data folder before MariaDB touches it…": info,
		"Saved a copy to /backups/pre-recovery-x":                     good,
		"MariaDB is ready (PID 14371).":                               good,
		"Recovered. All 31 tables passed their check.":                good,
		"The last shutdown wasn't clean. MariaDB was force-stopped.":  warn,
		"Couldn't check the tables: connection lost":                  warn,
		"2 of 31 tables have problems:":                               warn,
		"  shop.orders: marked as crashed":                            bad,
	} {
		if got := progressLevel(msg); got != want {
			t.Errorf("progressLevel(%q) = %d, want %d", msg, got, want)
		}
	}
}

func TestStartMovesPortAndSaysWhy(t *testing.T) {
	u, _ := newTestUI(t)
	u.prepare = func(_ context.Context, s *mariadb.Server) (string, error) {
		s.Port = 4406
		return "Port 3307 is in use by mysqld (PID 412) from XAMPP, so MariaDB will use port 4406 from now on.", nil
	}
	// The test server has no data folder, so the start itself fails; the
	// move must still be shown.
	u.finishStart(u.runStart(false))
	if u.port != 4406 || !strings.Contains(u.detail.Text, "4406") {
		t.Errorf("port %d, detail %q; want 4406", u.port, u.detail.Text)
	}
	lines := u.logLines()
	if countContaining(lines, "from XAMPP, so MariaDB will use port 4406") != 1 || countContaining(lines, "Couldn't start") != 1 {
		t.Errorf("log = %q", lines)
	}
	if u.entries[0].lvl != warn {
		t.Errorf("the port move should be marked as a warning, got level %d", u.entries[0].lvl)
	}
}

func TestNoFreePortStopsTheStart(t *testing.T) {
	u, _ := newTestUI(t)
	u.prepare = func(context.Context, *mariadb.Server) (string, error) {
		return "", errors.New("port 3307 is in use by a program (PID 9), and there's no free port from 3308 to 3407")
	}
	u.finishStart(u.runStart(false))
	if countContaining(u.logLines(), "Couldn't start: port 3307 is in use") != 1 || u.port != 3307 {
		t.Errorf("port %d, log %q", u.port, u.logLines())
	}
}

func TestBusyLockIsExplained(t *testing.T) {
	u, _ := newTestUI(t)
	busy := fmt.Errorf("mariadb: %w", mariadb.ErrBusy)

	u.busy = true
	u.showBusy("Starting…")
	u.finishStart(startResult{port: 3307, err: busy})
	if u.busy || u.status.Text != "Stopped" || u.action.Disabled() {
		t.Errorf("after a busy start: busy=%v status=%q disabled=%v", u.busy, u.status.Text, u.action.Disabled())
	}

	u.show(77)
	u.busy = true
	u.showBusy("Stopping…")
	u.finishKill(busy)
	if u.status.Text != "Running" || u.action.Disabled() {
		t.Errorf("after a busy force-stop: status=%q disabled=%v", u.status.Text, u.action.Disabled())
	}
	if n := countContaining(u.logLines(), "Another Keel window"); n != 2 {
		t.Errorf("the busy note was logged %d times, want 2: %q", n, u.logLines())
	}
}

// A failed force-stop used to leave the window stuck on "Stopping…".
func TestFailedForceStopRestoresTheCard(t *testing.T) {
	u, _ := newTestUI(t)
	u.show(77)
	u.busy = true
	u.showBusy("Stopping…")
	u.finishKill(errors.New("operation not permitted"))
	if u.busy || u.status.Text != "Running" || u.action.Text != "Stop" || u.action.Disabled() {
		t.Errorf("status=%q action=%q disabled=%v", u.status.Text, u.action.Text, u.action.Disabled())
	}
	if countContaining(u.logLines(), "Couldn't force-stop: operation not permitted") != 1 {
		t.Errorf("log = %q", u.logLines())
	}
}

func TestMoreMenuFollowsState(t *testing.T) {
	u, _ := newTestUI(t)
	enabled := func() map[string]bool {
		m := map[string]bool{}
		for _, it := range u.moreMenu().Items {
			if !it.IsSeparator {
				m[it.Label] = !it.Disabled
			}
		}
		return m
	}
	stopped := enabled()
	if !stopped["Back up now"] || !stopped["Restore a copy…"] || !stopped["Repair…"] || stopped["Check tables"] || !stopped["Open backups folder"] {
		t.Errorf("stopped: %v", stopped)
	}
	u.show(42)
	if running := enabled(); !running["Check tables"] || !running["Back up now"] {
		t.Errorf("running: %v", running)
	}
	u.busy = true
	u.showBusy("Starting…")
	busy := enabled()
	for _, label := range []string{"Back up now", "Restore a copy…", "Repair…", "Check tables"} {
		if busy[label] {
			t.Errorf("%q should be disabled while busy", label)
		}
	}
	if !u.more.Disabled() {
		t.Error("the ⋯ button should be disabled while busy")
	}
}

func TestRepairModeIsShown(t *testing.T) {
	u, _ := newTestUI(t)
	u.show(77)
	u.noteRepairMode(true)
	u.noteRepairMode(true) // noticed again on the next check
	if u.status.Text != "Repair mode" || u.action.Text != "Stop" {
		t.Errorf("status %q, action %q", u.status.Text, u.action.Text)
	}
	if n := countContaining(u.logLines(), "still in repair mode"); n != 1 {
		t.Errorf("logged %d times, want once: %q", n, u.logLines())
	}
	u.noteRepairMode(false)
	if u.status.Text != "Running" {
		t.Errorf("after repair mode ended: %q", u.status.Text)
	}
}

func TestNotSetUpYetIsShown(t *testing.T) {
	u, _ := newTestUI(t)
	u.setUp = false
	u.applyCheck(0, true, "")
	if !u.shutdown.Visible() || !strings.Contains(u.shutdown.Text, "Not set up yet") || u.shutdownIcon.Visible() || u.banner.Visible() {
		t.Errorf("status bar %q (shown %v)", u.shutdown.Text, u.shutdown.Visible())
	}
	u.setUp = true
	u.applyCheck(0, true, "")
	if u.shutdown.Text != "Last shutdown was clean" {
		t.Errorf("once set up: %q", u.shutdown.Text)
	}
}

func TestStartFailureOffersRepair(t *testing.T) {
	u, w := newTestUI(t)
	err := fmt.Errorf("mariadb: %w (exit status 1)\nlast lines of mariadb.log:\n"+
		"2026-11-03 14:39:12 0 [Note] Server socket created on IP: '127.0.0.1', port: '3307'.\n"+
		"2026-11-03 14:39:12 0 [ERROR] Fatal error: Can't open and lock privilege tables: Incorrect file format 'global_priv'\n"+
		"2026-11-03 14:39:12 0 [ERROR] Aborting", mariadb.ErrExitedDuringStartup)
	u.finishStart(startResult{port: 3307, err: err})
	if w.Canvas().Overlays().Top() == nil {
		t.Error("a failed start should open the repair offer")
	}
	if countContaining(u.logLines(), "MariaDB quit while starting: Fatal error: Can't open and lock privilege tables") != 1 {
		t.Errorf("log = %q", u.logLines())
	}
}

func TestStartErrorLine(t *testing.T) {
	for msg, want := range map[string]string{
		"x\n2026 [ERROR] Plugin 'Aria' registration failed.\n2026 [ERROR] Aborting":       "Plugin 'Aria' registration failed.",
		"x\n2026 [ERROR] Aborting\n2026 [ERROR] Fatal error: Can't open privilege tables": "Fatal error: Can't open privilege tables",
		"mariadb: server exited during startup (signal: killed)":                          "",
	} {
		if got := startErrorLine(errors.New(msg)); got != want {
			t.Errorf("startErrorLine(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestRepairSummary(t *testing.T) {
	for _, tt := range []struct {
		name      string
		rep       *mariadb.RepairReport
		err       error
		title     string
		wantParts []string
	}{
		{"fixed", &mariadb.RepairReport{Copy: "/b/pre-repair-x", Repaired: []string{"mysql.global_priv"}, Checked: 30},
			nil, "Repaired", []string{"Repaired mysql.global_priv.", "All 30 tables pass", "/b/pre-repair-x"}},
		{"aria", &mariadb.RepairReport{AriaReset: true, Checked: 30}, nil, "Repaired", []string{"Rebuilt Aria's damaged log files."}},
		{"nothing", &mariadb.RepairReport{Checked: 30}, nil, "Nothing needed repairing", []string{"All 30 tables pass"}},
		{"left", &mariadb.RepairReport{Remaining: []mariadb.TableProblem{{Table: "shop.orders", Message: "missing (InnoDB tables can't be repaired in place; restore a copy from before the damage)"}}},
			nil, "Some damage is left", []string{"Still damaged:", "• shop.orders: missing", "restore a copy"}},
		{"failed", &mariadb.RepairReport{Copy: "/b/pre-repair-y"}, errors.New("mariadb: MariaDB couldn't start even in repair mode\nlog lines"),
			"The repair didn't finish", []string{"couldn't start even in repair mode", "/b/pre-repair-y"}},
		{"refused", nil, errors.New("mariadb: another Keel is starting or stopping this MariaDB right now"), "The repair didn't finish", []string{"another Keel"}},
	} {
		title, body := repairSummary(tt.rep, tt.err)
		if title != tt.title {
			t.Errorf("%s: title %q, want %q", tt.name, title, tt.title)
		}
		for _, part := range tt.wantParts {
			if !strings.Contains(body, part) {
				t.Errorf("%s: body doesn't contain %q:\n%s", tt.name, part, body)
			}
		}
		if strings.Contains(body, "log lines") || strings.Contains(body, "mariadb: ") {
			t.Errorf("%s: body should show only the first line, without the package name:\n%s", tt.name, body)
		}
	}
}

func TestBackupLabelsAreUnique(t *testing.T) {
	at := time.Date(2026, 11, 3, 12, 15, 0, 0, time.Local)
	labels := backupLabels([]mariadb.Backup{
		{Kind: mariadb.Manual, Taken: at.Add(30 * time.Second)},
		{Kind: mariadb.Manual, Taken: at},
		{Kind: mariadb.BeforeRecovery, Taken: at},
	})
	want := []string{
		"Tue 3 Nov 2026, 12:15  ·  Backup",
		"Tue 3 Nov 2026, 12:15  ·  Backup (2)",
		"Tue 3 Nov 2026, 12:15  ·  Before recovery",
	}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Errorf("labels = %q, want %q", labels, want)
	}
}

func TestMaintenanceRunsWorkThenReports(t *testing.T) {
	u, _ := newTestUI(t)
	ran, started := false, false
	r := u.runMaintenance(
		func(wasRunning bool, err error) bool { started = wasRunning; return false },
		func(context.Context) error { ran = true; return errors.New("disk full") })
	var reported error
	u.busy = true
	u.showBusy("Backing up…")
	u.finishMaintenance(r, func(err error) { reported = err })
	if !ran || started || reported == nil || reported.Error() != "disk full" {
		t.Errorf("ran %v, wasRunning %v, reported %v", ran, started, reported)
	}
	if u.busy || u.status.Text != "Stopped" || u.action.Disabled() || u.more.Disabled() {
		t.Errorf("after maintenance: busy %v, status %q", u.busy, u.status.Text)
	}
}

// TestThemeHasBothModes checks Keel's own colours exist in light and dark
// mode, and that the two modes really differ.
func TestThemeHasBothModes(t *testing.T) {
	th := keelTheme{}
	for _, name := range []fyne.ThemeColorName{
		colorBar, colorCard, colorCardBorder, colorWarnFill, colorWarnEdge,
		theme.ColorNameBackground, theme.ColorNameForeground, theme.ColorNamePrimary,
	} {
		dark, light := th.Color(name, theme.VariantDark), th.Color(name, theme.VariantLight)
		if _, ok := darkColors[name]; !ok {
			t.Errorf("%s has no dark colour", name)
		}
		if _, ok := lightColors[name]; !ok {
			t.Errorf("%s has no light colour", name)
		}
		if sameColor(dark, light) {
			t.Errorf("%s is the same in light and dark mode", name)
		}
	}
}

// fixedVariant shows Keel's theme in one mode regardless of the system,
// for screenshots.
type fixedVariant struct {
	keelTheme
	v fyne.ThemeVariant
}

func (f fixedVariant) Color(n fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	return f.keelTheme.Color(n, f.v)
}

// TestScreenshot saves pictures of the window when KEEL_SCREENSHOT is set
// to a folder. It's for checking the look without opening the app.
func TestScreenshot(t *testing.T) {
	dir := os.Getenv("KEEL_SCREENSHOT")
	if dir == "" {
		t.Skip("set KEEL_SCREENSHOT=/path/to/folder to save screenshots")
	}
	for _, mode := range []struct {
		name string
		v    fyne.ThemeVariant
	}{{"dark", theme.VariantDark}, {"light", theme.VariantLight}} {
		u, w := newThemedTestUI(t, fixedVariant{v: mode.v})
		u.server.DataDir = "/Users/kody/personal/keel-lab/data"
		home := t.TempDir()
		u.parts = []*part{newPart(u.window, newMailService(setup.Options{Home: home}),
			setup.OpenSettings(filepath.Join(home, "keel-settings.json")))}
		w.SetContent(u.content())
		u.setSites("/Users/kody/Documents/Keel/htdocs")
		u.setVersion("13.0.2")
		u.log(info, "Watching the MariaDB in /Users/kody/personal/keel-lab/data.")
		u.applyCheck(0, false, "MariaDB was still running when it went away (a crash, a power cut, or a kill).")
		save(t, w, filepath.Join(dir, mode.name+"-stopped.png"))

		for _, msg := range []string{
			"The last shutdown wasn't clean. MariaDB was still running when it went away.",
			"Saving a copy of the data folder before MariaDB touches it…",
			"Saved a copy to /Users/kody/personal/keel-lab/backups/pre-recovery-2026-11-03-121500",
			"Starting MariaDB on port 3307.",
			"MariaDB is ready (PID 14371).",
			"Checking every table…",
			"Recovered. All 31 tables passed their check.",
		} {
			u.log(progressLevel(msg), msg)
		}
		u.applyCheck(14371, true, "")
		save(t, w, filepath.Join(dir, mode.name+"-running.png"))

		u.showMoreMenu()
		save(t, w, filepath.Join(dir, mode.name+"-menu.png"))
		w.Canvas().Overlays().Remove(w.Canvas().Overlays().Top())

		u.applyCheck(0, true, "")
		u.finishStart(startResult{port: 3307, err: fmt.Errorf("mariadb: %w (exit status 1)\n"+
			"2026-11-03 14:39:12 0 [ERROR] Fatal error: Can't open and lock privilege tables: Incorrect file format 'global_priv'",
			mariadb.ErrExitedDuringStartup)})
		save(t, w, filepath.Join(dir, mode.name+"-repair.png"))
		w.Canvas().Overlays().Remove(w.Canvas().Overlays().Top())

		_, body := repairSummary(&mariadb.RepairReport{Copy: "/Users/kody/personal/keel-lab/backups/pre-repair-2026-11-03-145225",
			Repaired: []string{"mysql.global_priv"}, Checked: 30}, nil)
		u.inform("Repaired", body)
		save(t, w, filepath.Join(dir, mode.name+"-repaired.png"))
		w.Canvas().Overlays().Remove(w.Canvas().Overlays().Top())
	}
}

func save(t *testing.T, w fyne.Window, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// The real window re-lays out every frame. The test canvas doesn't, so
	// do it by hand: twice, because wrapped text only knows its height
	// after the first pass gives it a width.
	w.Content().Refresh()
	w.Content().Refresh()
	if err := png.Encode(f, w.Canvas().Capture()); err != nil {
		t.Fatal(err)
	}
}

func sameColor(a, b color.Color) bool {
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	return ar == br && ag == bg && ab == bb && aa == ba
}

func countContaining(lines []string, s string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, s) {
			n++
		}
	}
	return n
}
