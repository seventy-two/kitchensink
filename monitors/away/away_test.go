package away

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/seventy-two/kitchensink/monitor"
	"github.com/seventy-two/kitchensink/monitor/monitortest"
)

const (
	hall   = "binary_sensor.hall"
	tv     = "media_player.tv"
	yuzu   = "media_player.yuzu"
	person = "person.me"
)

// house is a fake Home Assistant with a clock.
type house struct {
	t    *testing.T
	m    *Monitor
	env  monitor.Env
	now  time.Time
	past map[string][]entity
	down bool
}

func newHouse(t *testing.T) *house {
	h := &house{t: t, now: time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC), past: map[string][]entity{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		if r.URL.Path == "/api/states" {
			var out []entity
			for _, p := range h.past {
				out = append(out, p[len(p)-1])
			}
			json.NewEncoder(w).Encode(out)
			return
		}
		from, err := time.Parse(time.RFC3339, strings.TrimPrefix(r.URL.Path, "/api/history/period/"))
		require.NoError(t, err)
		out := [][]entity{}
		for _, id := range strings.Split(r.URL.Query().Get("filter_entity_id"), ",") {
			var l []entity
			for _, e := range h.past[id] {
				if e.Changed.Before(from) {
					// The state at the start, stamped with the start.
					e.Changed = from
					l = []entity{e}
					continue
				}
				if len(l) > 0 {
					e.ID = ""
				}
				l = append(l, e)
			}
			out = append(out, l)
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	raw, _ := json.Marshal(map[string]any{
		"url": srv.URL, "token": "secret", "person": person,
		"watch": []Watch{{hall, "Motion in the hallway"}, {tv, "TV on"}, {yuzu, "Music on Yuzu"}},
	})
	var err error
	h.m, err = New(raw)
	require.NoError(t, err)
	h.env = monitortest.Env(h.now)
	h.env.Now = func() time.Time { return h.now }
	for id, s := range map[string]string{hall: "off", tv: "off", yuzu: "idle", person: "not_home"} {
		h.set(id, s)
	}
	h.wait(time.Hour)
	return h
}

func (h *house) set(id, state string) {
	h.past[id] = append(h.past[id], entity{ID: id, State: state, Changed: h.now})
}

func (h *house) wait(d time.Duration) { h.now = h.now.Add(d) }

func (h *house) act(kind, id string) {
	h.t.Helper()
	require.NoError(h.t, h.m.Act(context.Background(), h.env, monitor.Action{Type: kind, ID: id}))
}

func (h *house) poll() []monitor.Event {
	res, err := h.m.Poll(context.Background(), h.env)
	assert.Equal(h.t, h.down, err != nil)
	return res.Events
}

func (h *house) titles() []string {
	out := []string{}
	for _, e := range h.poll() {
		out = append(out, e.Title)
	}
	return out
}

// watching switches it on and takes the first event.
func watching(t *testing.T) *house {
	h := newHouse(t)
	h.act("toggle", watchID)
	assert.Equal(t, []string{"Watching the house"}, h.titles())
	assert.Empty(t, h.titles())
	h.wait(time.Minute)
	return h
}

func TestNothingWhileOff(t *testing.T) {
	h := newHouse(t)
	assert.Empty(t, h.titles())
	h.set(hall, "on")
	assert.Empty(t, h.titles())
}

func TestAlerts(t *testing.T) {
	h := watching(t)
	h.set(hall, "on")
	events := h.poll()
	require.Len(t, events, 1)
	assert.Equal(t, "At home: Motion in the hallway", events[0].Title)
	assert.Equal(t, monitor.PriorityHigh, events[0].Priority)
	assert.Equal(t, "18:01:00 Motion in the hallway", events[0].Body)
	assert.Empty(t, h.titles(), "still on")

	h.wait(time.Minute)
	h.set(hall, "off")
	h.set(tv, "on")
	h.set(yuzu, "playing")
	assert.Equal(t, []string{"At home: TV on and 1 more"}, h.titles())
	h.wait(time.Minute)
	h.set(hall, "on")
	assert.Empty(t, h.titles(), "again within ten minutes")
	h.wait(time.Minute)
	h.set(hall, "off")
	h.wait(20 * time.Minute)
	assert.Empty(t, h.titles())
	h.set(hall, "on")
	assert.Equal(t, []string{"At home: Motion in the hallway"}, h.titles())
}

func TestBetweenPolls(t *testing.T) {
	h := watching(t)
	h.set(yuzu, "playing")
	h.wait(2 * time.Second)
	h.set(yuzu, "idle")
	h.wait(time.Second)
	assert.Empty(t, h.titles(), "not in the history for sure yet")
	h.wait(10 * time.Second)
	assert.Equal(t, []string{"At home: Music on Yuzu"}, h.titles())
	assert.Empty(t, h.titles())
}

func TestRestartIsntAnAlert(t *testing.T) {
	h := watching(t)
	for _, s := range []string{"unavailable", "off"} {
		h.set(hall, s)
		h.set(tv, s)
		h.wait(20 * time.Second)
	}
	assert.Empty(t, h.titles())
}

func TestOutage(t *testing.T) {
	h := watching(t)
	h.down = true
	assert.Empty(t, h.titles())
	h.wait(5 * time.Minute)
	h.set(hall, "on")
	h.wait(30 * time.Second)
	h.set(hall, "off")
	h.wait(5 * time.Minute)
	assert.Equal(t, []string{"Can't see the house"}, h.titles())
	assert.Empty(t, h.titles())
	h.down = false
	assert.Equal(t, []string{"At home: Motion in the hallway", "Home's back in touch"}, h.titles())
	assert.Empty(t, h.titles())
}

func TestDropped(t *testing.T) {
	h := watching(t)
	h.set(hall, "unavailable")
	assert.Empty(t, h.titles())
	h.wait(20 * time.Second)
	assert.Empty(t, h.titles())
	h.wait(11 * time.Minute)
	assert.Equal(t, []string{"At home: lost touch with a sensor or device"}, h.titles())
	assert.Empty(t, h.titles())
	h.set(hall, "on")
	assert.Equal(t, []string{"At home: Motion in the hallway"}, h.titles())
}

func TestOfflineAtStartSaidOnce(t *testing.T) {
	h := newHouse(t)
	h.set(hall, "unavailable")
	h.wait(time.Hour)
	h.act("on", "")
	events := h.poll()
	require.Len(t, events, 1)
	assert.Contains(t, events[0].Body, "Offline, so not watched: Motion in the hallway.")
	assert.Empty(t, h.titles())
}

func TestHome(t *testing.T) {
	h := watching(t)
	h.set(person, "home")
	h.set(hall, "on")
	assert.Empty(t, h.titles(), "it's the user")
	h.wait(6 * time.Minute)
	assert.Equal(t, []string{"Welcome home"}, h.titles())
	h.set(tv, "on")
	assert.Empty(t, h.titles(), "off now")
}

func TestActions(t *testing.T) {
	h := newHouse(t)
	h.act("on", "")
	assert.ErrorIs(t, h.m.Act(context.Background(), h.env, monitor.Action{Type: "on"}), monitor.ErrQuiet)
	assert.ErrorIs(t, h.m.Act(context.Background(), h.env, monitor.Action{Type: "toggle", ID: "x"}), monitor.ErrBadAction)
	h.act("off", "")
	assert.Empty(t, h.titles())
}
