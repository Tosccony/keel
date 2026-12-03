package main

import (
	"context"
	"net/url"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/Tosccony/keel/internal/setup"
)

// service is a part of Keel other than MariaDB, which has its own,
// richer controller (ui.go): the mail catcher, the FTP server, Apache, and
// so on. Its methods may be called off the UI thread, one at a time.
type service interface {
	ID() string // key in the settings file (setup.PartMail...)
	Name() string
	Icon() fyne.Resource
	// Start starts it. note, if not empty, tells the user something, such
	// as a port that had to move.
	Start(ctx context.Context) (note string, err error)
	Stop(ctx context.Context) error
	Running() bool
	Detail() string         // the line under the name: ports, addresses
	OpenURL() string        // what Open shows, or "" for nothing
	Menu() []*fyne.MenuItem // the part's own ⋯ items
}

// part shows a service as a card, and runs its start and stop off the UI
// thread. Its fields are only touched on the UI thread.
type part struct {
	*window
	svc      service
	settings *setup.Settings
	card     *serviceCard
	mu       sync.Mutex // one start or stop at a time
	busy     bool
	running  bool
}

func newPart(w *window, svc service, settings *setup.Settings) *part {
	p := &part{window: w, svc: svc, settings: settings}
	p.card = newServiceCard(svc.Name(), svc.Icon(), p.onAction, p.open, p.showMenu)
	if pr, ok := svc.(progressReporter); ok {
		pr.SetProgress(func(msg string) { fyne.Do(func() { p.log(info, msg) }) })
	}
	if tr, ok := svc.(taskRunner); ok {
		tr.SetTaskRunner(p.runTask)
	}
	p.show()
	return p
}

func (p *part) object() fyne.CanvasObject { return p.card.object() }

func (p *part) show() {
	if p.running {
		p.card.showRunning(p.svc.Detail(), p.svc.OpenURL() != "")
	} else {
		p.card.showStopped(p.svc.Detail())
	}
}

func (p *part) onAction() {
	if p.busy {
		return
	}
	if p.running {
		p.stop()
	} else {
		p.start()
	}
}

// partResult is what a start or stop hands back to the UI thread.
type partResult struct {
	note    string
	err     error
	running bool
}

func (p *part) start() {
	p.busy = true
	p.card.showBusy("Starting…")
	go func() {
		r := p.runStart()
		fyne.Do(func() { p.finishStart(r) })
	}()
}

func (p *part) runStart() partResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	note, err := p.svc.Start(context.Background())
	return partResult{note: note, err: err, running: p.svc.Running()}
}

func (p *part) finishStart(r partResult) {
	p.busy = false
	p.running = r.running
	p.show()
	if r.note != "" {
		p.log(warn, r.note)
	}
	if r.err != nil {
		p.log(bad, "Couldn't start "+p.svc.Name()+": "+plain(r.err))
		p.inform("Couldn't start "+p.svc.Name(), plain(r.err))
		return
	}
	p.log(good, p.svc.Name()+" is running: "+p.svc.Detail()+".")
}

func (p *part) stop() {
	p.busy = true
	p.card.showBusy("Stopping…")
	go func() {
		r := p.runStop()
		fyne.Do(func() { p.finishStop(r) })
	}()
}

func (p *part) runStop() partResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.svc.Stop(context.Background())
	return partResult{err: err, running: p.svc.Running()}
}

func (p *part) finishStop(r partResult) {
	p.busy = false
	p.running = r.running
	p.show()
	if r.err != nil {
		p.log(bad, "Couldn't stop "+p.svc.Name()+": "+plain(r.err))
		return
	}
	p.log(info, p.svc.Name()+" stopped.")
}

func (p *part) open() {
	if link, err := url.Parse(p.svc.OpenURL()); err == nil {
		fyne.CurrentApp().OpenURL(link)
	}
}

// menu is the part's own items, then "Start when Keel opens". The card
// is redrawn after any of the part's own items, which can change what it
// shows (FTP's Show password).
func (p *part) menu() *fyne.Menu {
	items := p.svc.Menu()
	for _, it := range items {
		if do := it.Action; do != nil {
			it.Action = func() { do(); p.show() }
		}
	}
	auto := fyne.NewMenuItem("Start when Keel opens", func() {
		on := !p.settings.Autostart(p.svc.ID())
		if err := p.settings.SetAutostart(p.svc.ID(), on); err != nil {
			p.log(bad, "Couldn't save that: "+err.Error())
		}
	})
	auto.Checked = p.settings.Autostart(p.svc.ID())
	if len(items) > 0 {
		items = append(items, fyne.NewMenuItemSeparator())
	}
	if p.running {
		restart := fyne.NewMenuItem("Restart", p.restart)
		restart.Icon = theme.ViewRefreshIcon()
		items = append(items, restart)
	}
	items = append(items, auto)
	if p.busy {
		for _, it := range items {
			it.Disabled = true
		}
	}
	return fyne.NewMenu("", items...)
}

func (p *part) showMenu() {
	widget.ShowPopUpMenuAtRelativePosition(p.menu(), p.win.Canvas(),
		fyne.NewPos(0, p.card.more.Size().Height), p.card.more)
}

// taskRunner is a service whose menu starts longer jobs, such as turning
// on Perl (a download, then a restart). The part runs them.
type taskRunner interface {
	SetTaskRunner(func(label string, work func(context.Context) (string, error)))
}

// runTask runs work off the UI thread with the card busy, then restarts the
// part if it was running, so it picks up the change. work's note goes to
// the log.
func (p *part) runTask(label string, work func(context.Context) (string, error)) {
	if p.busy {
		return
	}
	wasRunning := p.running
	p.busy = true
	p.card.showBusy(label + "…")
	go func() {
		r := p.doTask(wasRunning, work)
		fyne.Do(func() { p.finishTask(label, r) })
	}()
}

// taskResult is what doTask hands back to the UI thread.
type taskResult struct {
	notes   []string
	err     error
	running bool
}

// doTask is runTask's work, off the UI thread.
func (p *part) doTask(wasRunning bool, work func(context.Context) (string, error)) taskResult {
	ctx := context.Background()
	p.mu.Lock()
	defer p.mu.Unlock()
	var r taskResult
	note, err := work(ctx)
	r.notes = append(r.notes, note)
	if err == nil && wasRunning {
		if err = p.svc.Stop(ctx); err == nil {
			note, err = p.svc.Start(ctx)
			r.notes = append(r.notes, note)
		}
	}
	r.err, r.running = err, p.svc.Running()
	return r
}

// finishTask shows how a task went, on the UI thread.
func (p *part) finishTask(label string, r taskResult) {
	p.busy = false
	p.running = r.running
	p.show()
	for _, n := range r.notes {
		if n != "" {
			p.log(info, n)
		}
	}
	if r.err != nil {
		p.log(bad, label+" didn't work: "+plain(r.err))
		p.inform(label+" didn't work", plain(r.err))
	}
}

// restart stops the part and starts it again, to pick up changed
// settings.
func (p *part) restart() {
	p.busy = true
	p.card.showBusy("Restarting…")
	go func() {
		stopped := p.runStop()
		if stopped.err != nil {
			fyne.Do(func() { p.finishStop(stopped) })
			return
		}
		r := p.runStart()
		fyne.Do(func() { p.finishStart(r) })
	}()
}

// checkNow looks, in the background, whether the part stopped or started
// outside Keel (a crash, or Apache left running by an earlier Keel), and
// updates the card.
func (p *part) checkNow() {
	if p.busy {
		return
	}
	go func() {
		if !p.mu.TryLock() {
			return // a start or stop is running
		}
		running := p.svc.Running()
		p.mu.Unlock()
		fyne.Do(func() { p.applyCheck(running) })
	}()
}

func (p *part) applyCheck(running bool) {
	if p.busy || running == p.running {
		return
	}
	p.running = running
	p.show()
	if running {
		p.log(info, p.svc.Name()+" is running, started outside this window.")
	} else {
		p.log(warn, p.svc.Name()+" stopped without Keel asking.")
	}
}

// autostart starts the part if it's set to start when Keel opens.
func (p *part) autostart() {
	if p.settings.Autostart(p.svc.ID()) && !p.running && !p.busy {
		p.start()
	}
}
