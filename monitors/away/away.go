// Package away watches a home through Home Assistant while nobody's in, and
// raises a high-priority event when something there comes on: a motion
// sensor, a light, the TV, music.
//
// It watches only while switched on, from its panel, and switches itself off
// once the user has been home a few minutes. Anything that came on and went
// off between polls, or while Home Assistant couldn't be reached, is found
// in Home Assistant's history. It also says when Home Assistant can't be
// reached, or something watched drops off, as then it can't see.
package away

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
)

func init() {
	monitor.Register("away", func(c json.RawMessage) (monitor.Monitor, error) { return New(c) })
}

// Config is the monitor's config.
type Config struct {
	// URL is Home Assistant's base URL, e.g. "http://homeassistant.local:8123".
	URL string `json:"url"`
	// Token is a Home Assistant long-lived access token.
	Token string `json:"token"`
	// Watch is what to watch.
	Watch []Watch `json:"watch"`
	// Person, if set, is the entity (person.me) that says whether the user
	// is home: nothing alerts while they are.
	Person string `json:"person"`
	// HomeAfter is how long Person must be home before watching switches
	// itself off. It defaults to 5 minutes.
	HomeAfter monitor.Duration `json:"homeAfter"`
	// Again is how long after an alert the same thing coming on again
	// stays silent. It defaults to 10 minutes.
	Again monitor.Duration `json:"again"`
	// OfflineAfter is how long Home Assistant, or something watched, can
	// be out of reach before an event says so. It defaults to 10 minutes.
	OfflineAfter monitor.Duration `json:"offlineAfter"`
}

// Watch is one thing to watch.
type Watch struct {
	// Entity is its Home Assistant ID, e.g. "media_player.tv".
	Entity string `json:"entity"`
	// Name says what's happened when it comes on, e.g. "Motion in the
	// hallway". Entities with the same name alert as one.
	Name string `json:"name"`
}

// Monitor is the watcher.
type Monitor struct {
	cfg Config
}

// New builds the monitor from its JSON config.
func New(raw json.RawMessage) (*Monitor, error) {
	c := Config{
		HomeAfter:    monitor.Duration(5 * time.Minute),
		Again:        monitor.Duration(10 * time.Minute),
		OfflineAfter: monitor.Duration(10 * time.Minute),
	}
	if err := monitor.Decode(raw, &c); err != nil {
		return nil, err
	}
	c.URL = strings.TrimRight(c.URL, "/")
	if c.URL == "" || c.Token == "" {
		return nil, fmt.Errorf("away needs Home Assistant's url and a token")
	}
	if len(c.Watch) == 0 {
		return nil, fmt.Errorf("away needs something to watch")
	}
	for _, w := range c.Watch {
		if !strings.Contains(w.Entity, ".") || w.Name == "" {
			return nil, fmt.Errorf("each watch needs an entity like light.desk and a name, not %+v", w)
		}
	}
	return &Monitor{cfg: c}, nil
}

const (
	stateKey = "watching"
	// watchID is the checklist row that switches watching on and off.
	watchID = "watch"
	// recorded is how long Home Assistant is given to write a change to
	// its history (it does so every few seconds) before it's asked.
	recorded = 8 * time.Second
)

// memory is what's kept between polls while watching.
type memory struct {
	// On is whether it's watching, and Since from when.
	On    bool      `json:"on"`
	Since time.Time `json:"since,omitzero"`
	// Started is whether the first poll since switching on has been made,
	// which only notes how things are.
	Started bool `json:"started,omitempty"`
	// Seen is each entity as last seen.
	Seen map[string]seen `json:"seen,omitempty"`
	// Alerted is when each name last came on and alerted.
	Alerted map[string]time.Time `json:"alerted,omitempty"`
	// Last is the last alert, for the panel.
	Last     string    `json:"last,omitempty"`
	LastTime time.Time `json:"lastTime,omitzero"`
	// DownSince is when Home Assistant stopped answering, and DownTold
	// whether an event has said so.
	DownSince time.Time `json:"downSince,omitzero"`
	DownTold  bool      `json:"downTold,omitempty"`
}

// seen is an entity's state, when it changed to it, and whether it's been
// reported as offline since.
type seen struct {
	State   string    `json:"state"`
	Changed time.Time `json:"changed"`
	Told    bool      `json:"told,omitempty"`
}

// active says whether a state means something's on. A media player that's
// idle or paused isn't playing.
func active(state string) bool {
	switch state {
	case "off", "standby", "idle", "paused":
		return false
	}
	return !offline(state)
}

func offline(state string) bool {
	return state == "unavailable" || state == "unknown" || state == ""
}

// Act switches watching: "toggle" from the panel's switch, or "on" and
// "off" for scripts.
func (m *Monitor) Act(ctx context.Context, env monitor.Env, a monitor.Action) error {
	var mem memory
	if _, err := env.State.Get(stateKey, &mem); err != nil {
		return err
	}
	on := !mem.On
	switch {
	case a.Type == "toggle" && a.ID == watchID:
	case a.Type == "on" || a.Type == "off":
		on = a.Type == "on"
	default:
		return fmt.Errorf("%w: unknown action %q on %q", monitor.ErrBadAction, a.Type, a.ID)
	}
	if on == mem.On {
		return monitor.ErrQuiet
	}
	if !on {
		return env.State.Set(stateKey, memory{})
	}
	return env.State.Set(stateKey, memory{On: true, Since: env.Now()})
}

func (m *Monitor) Poll(ctx context.Context, env monitor.Env) (monitor.Result, error) {
	var mem memory
	if _, err := env.State.Get(stateKey, &mem); err != nil {
		return monitor.Result{}, err
	}
	if mem.Alerted == nil {
		mem.Alerted = map[string]time.Time{} // an empty one isn't stored
	}
	now := env.Now()
	ha := &client{http: env.HTTP, base: m.cfg.URL, token: m.cfg.Token}
	states, err := ha.states(ctx)
	if err != nil {
		return m.down(env, mem, now, err)
	}
	if !mem.On {
		return m.panel(mem, states, now), nil
	}

	var events []monitor.Event
	home := false
	if m.cfg.Person != "" {
		p := states[m.cfg.Person]
		home = p.State == "home"
		if mem.Started && home && now.Sub(p.Changed) >= time.Duration(m.cfg.HomeAfter) &&
			now.Sub(mem.Since) >= time.Duration(m.cfg.HomeAfter) {
			events = append(events, monitor.Event{
				Key: key("home", mem.Since), Time: now, Priority: monitor.PriorityNormal,
				Title: "Welcome home", Body: "Stopped watching the house.",
			})
			mem = memory{}
			if err := env.State.Set(stateKey, mem); err != nil {
				return monitor.Result{}, err
			}
			res := m.panel(mem, states, now)
			res.Events = events
			return res, nil
		}
	}

	if !mem.Started {
		mem.Started = true
		mem.Seen = map[string]seen{}
		for _, w := range m.cfg.Watch {
			s := states[w.Entity]
			mem.Seen[w.Entity] = seen{State: s.State, Changed: s.Changed, Told: offline(s.State)}
		}
		events = append(events, m.started(mem, now))
	} else {
		hits, err := m.changes(ctx, ha, mem, states, now)
		if err != nil {
			// Nothing's been noted as seen, so the next poll looks again.
			return m.down(env, mem, now, err)
		}
		if !home {
			events = append(events, m.alert(&mem, hits)...)
		}
		events = append(events, m.dropped(&mem, states, now)...)
	}
	if mem.DownTold {
		events = append(events, monitor.Event{
			Key: key("back", mem.DownSince), Time: now, Priority: monitor.PriorityNormal,
			Title: "Home's back in touch",
			Body:  fmt.Sprintf("Home Assistant was out of reach from %s to %s. It may not have recorded what happened in that time.", clock(mem.DownSince), clock(now)),
		})
	}
	mem.DownSince, mem.DownTold = time.Time{}, false
	if err := env.State.Set(stateKey, mem); err != nil {
		return monitor.Result{}, err
	}
	res := m.panel(mem, states, now)
	res.Events = events
	return res, nil
}

// hit is something that came on.
type hit struct {
	name string
	at   time.Time
}

// changes finds what's come on since the last poll and notes in mem.Seen
// how things are now. It changes nothing if it returns an error.
func (m *Monitor) changes(ctx context.Context, ha *client, mem memory, states map[string]entity, now time.Time) ([]hit, error) {
	var hits []hit
	names := map[string]string{}
	var look []string // changed, but not simply come on: ask the history
	var from time.Time
	later := map[string]bool{}
	for _, w := range m.cfg.Watch {
		names[w.Entity] = w.Name
		s, was := states[w.Entity], mem.Seen[w.Entity]
		switch {
		case s.Changed.Equal(was.Changed) || s.Changed.IsZero():
		case active(s.State) && !active(was.State):
			hits = append(hits, hit{w.Name, s.Changed})
		case now.Sub(s.Changed) < recorded:
			later[w.Entity] = true
		default:
			look = append(look, w.Entity)
			if !was.Changed.IsZero() && (from.IsZero() || was.Changed.Before(from)) {
				from = was.Changed
			}
		}
	}
	if len(look) > 0 && !from.IsZero() {
		past, err := ha.history(ctx, look, from)
		if err != nil {
			return nil, err
		}
		for id, changes := range past {
			was := mem.Seen[id]
			on := active(was.State)
			for _, c := range changes {
				if !c.Changed.After(was.Changed) {
					continue
				}
				if active(c.State) && !on {
					hits = append(hits, hit{names[id], c.Changed})
				}
				on = active(c.State)
			}
		}
	}
	for _, w := range m.cfg.Watch {
		s, was := states[w.Entity], mem.Seen[w.Entity]
		if later[w.Entity] {
			continue
		}
		if !s.Changed.Equal(was.Changed) || s.State != was.State {
			mem.Seen[w.Entity] = seen{State: s.State, Changed: s.Changed}
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return a.at.Compare(b.at) })
	return hits, nil
}

// alert makes one event of what's come on, leaving out names that alerted
// a short while before.
func (m *Monitor) alert(mem *memory, hits []hit) []monitor.Event {
	var names, lines []string
	var first time.Time
	for _, h := range hits {
		if last, ok := mem.Alerted[h.name]; ok && h.at.Sub(last) < time.Duration(m.cfg.Again) {
			continue
		}
		mem.Alerted[h.name] = h.at
		if first.IsZero() {
			first = h.at
		}
		names = append(names, h.name)
		lines = append(lines, h.at.In(london).Format("15:04:05")+" "+h.name)
	}
	if len(names) == 0 {
		return nil
	}
	mem.Last, mem.LastTime = strings.Join(names, ", "), first
	title := "At home: " + names[0]
	if n := len(names) - 1; n > 0 {
		title += fmt.Sprintf(" and %d more", n)
	}
	return []monitor.Event{{
		Key: key("alert:"+names[0], first), Time: first, Priority: monitor.PriorityHigh,
		Title: title, Body: strings.Join(lines, "\n"),
	}}
}

// dropped makes one event of the things that have been offline a while.
func (m *Monitor) dropped(mem *memory, states map[string]entity, now time.Time) []monitor.Event {
	var names []string
	var first time.Time
	for _, w := range m.cfg.Watch {
		// Seen can be a poll behind (see recorded), still holding the state
		// before, whose time says nothing about how long it's been offline.
		was := mem.Seen[w.Entity]
		if !offline(states[w.Entity].State) || !offline(was.State) || was.Told ||
			now.Sub(was.Changed) < time.Duration(m.cfg.OfflineAfter) {
			continue
		}
		was.Told = true
		mem.Seen[w.Entity] = was
		if first.IsZero() {
			first = was.Changed
		}
		names = append(names, w.Name)
	}
	if len(names) == 0 {
		return nil
	}
	return []monitor.Event{{
		Key: key("offline:"+names[0], first), Time: now, Priority: monitor.PriorityNormal,
		Title: "At home: lost touch with a sensor or device",
		Body:  "Offline, so it can't alert: " + strings.Join(unique(names), ", ") + ".",
	}}
}

// started is the event for switching on, which also shows alerts arrive.
func (m *Monitor) started(mem memory, now time.Time) monitor.Event {
	var on, off []string
	for _, w := range m.cfg.Watch {
		switch s := mem.Seen[w.Entity].State; {
		case offline(s):
			off = append(off, w.Name)
		case active(s):
			on = append(on, w.Name)
		}
	}
	body := "You'll get an alert like this one if anything comes on."
	if len(on) > 0 {
		body += " On already: " + strings.Join(unique(on), ", ") + "."
	}
	if len(off) > 0 {
		body += " Offline, so not watched: " + strings.Join(unique(off), ", ") + "."
	}
	return monitor.Event{
		Key: key("started", mem.Since), Time: now, Priority: monitor.PriorityHigh,
		Title: "Watching the house", Body: body, Until: now.Add(24 * time.Hour),
	}
}

// down handles a poll that couldn't reach Home Assistant.
func (m *Monitor) down(env monitor.Env, mem memory, now time.Time, cause error) (monitor.Result, error) {
	if !mem.On {
		return monitor.Result{}, cause
	}
	var res monitor.Result
	if mem.DownSince.IsZero() {
		mem.DownSince = now
	}
	if !mem.DownTold && now.Sub(mem.DownSince) >= time.Duration(m.cfg.OfflineAfter) {
		mem.DownTold = true
		res.Events = []monitor.Event{{
			Key: key("down", mem.DownSince), Time: now, Priority: monitor.PriorityHigh,
			Title: "Can't see the house",
			Body:  "Home Assistant hasn't answered since " + clock(mem.DownSince) + ": the power, the internet or its PC may be off. Nothing at home can alert until it's back.",
		}}
	}
	if err := env.State.Set(stateKey, mem); err != nil {
		return monitor.Result{}, err
	}
	return res, cause
}

// panel draws the switch and how each thing is.
func (m *Monitor) panel(mem memory, states map[string]entity, now time.Time) monitor.Result {
	row := monitor.Item{ID: watchID, Title: "Watch the house", Done: !mem.On, Subtitle: "Off"}
	sum := monitor.Stat{Label: "House", Value: "Not watching", Tone: monitor.ToneMuted}
	if mem.On {
		row.Subtitle = "Since " + clock(mem.Since)
		sum.Value, sum.Tone = "All quiet", monitor.ToneGood
		if mem.Last != "" {
			row.Detail = "Last: " + mem.Last + ", " + clock(mem.LastTime)
			sum.Value, sum.Detail, sum.Tone = mem.Last, clock(mem.LastTime), monitor.ToneWarn
		}
	}
	t := monitor.Block{Type: monitor.BlockTable, Columns: []monitor.Column{{Title: "Watched", Fill: true}, {Title: "Now"}, {Title: "Since"}}}
	missing := 0
	for _, w := range m.cfg.Watch {
		s := states[w.Entity]
		c := monitor.Cell{Text: s.State, Tone: monitor.ToneMuted}
		switch {
		case offline(s.State):
			c.Text, c.Tone = "offline", monitor.ToneWarn
			missing++
		case active(s.State):
			c.Tone = monitor.ToneAccent
		}
		since := ""
		if !s.Changed.IsZero() {
			since = clock(s.Changed)
		}
		t.Rows = append(t.Rows, []monitor.Cell{{Text: w.Name}, c, {Text: since}})
	}
	if mem.On && mem.Last == "" && missing > 0 {
		sum.Detail = fmt.Sprintf("%d offline", missing)
	}
	res := monitor.Result{
		Blocks: []monitor.Block{
			{Type: monitor.BlockChecklist, Switch: true, NoDelete: true, Items: []monitor.Item{row}},
			t,
		},
		Summary: []monitor.Stat{sum},
		Calm:    true,
	}
	if mem.On && !mem.LastTime.IsZero() {
		res.Relevant = monitor.Window{From: mem.LastTime, Until: mem.LastTime.Add(time.Hour)}
	}
	return res
}

func key(what string, t time.Time) string {
	return what + "@" + t.UTC().Format(time.RFC3339)
}

func unique(names []string) []string {
	var out []string
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func clock(t time.Time) string { return t.In(london).Format("Mon 15:04") }

var london = func() *time.Location {
	if l, err := time.LoadLocation("Europe/London"); err == nil {
		return l
	}
	return time.UTC
}()
