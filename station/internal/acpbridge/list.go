package acpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/Spanwire/station/station/internal/wire"
)

// The client's session/list, with this machine's doors' sessions in it (Spanwire #392).

// connect dials every door not connected yet and waits for each to say its sessions; a door that is gone is let go.
func (ls *locals) connect(ctx context.Context) []*door {
	all := ls.dialAll(ctx)
	// All at once: a door that says nothing costs one DoorWait, not one each.
	ok := make([]bool, len(all))
	var wg sync.WaitGroup
	for i, d := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok[i] = d.waitReady(ctx, DoorWait)
		}()
	}
	wg.Wait()
	var ready []*door
	for i, d := range all {
		if ok[i] {
			ready = append(ready, d)
		}
	}
	return ready
}

// dialAll dials every door not connected yet, one list at a time, so that two lists don't dial one door twice; it answers every door.
func (ls *locals) dialAll(ctx context.Context) []*door {
	ls.dialing.Lock()
	defer ls.dialing.Unlock()
	doors := ls.b.o.Doors
	var all []*door
	for _, name := range doors.List() {
		ls.mu.Lock()
		d := ls.doors[name]
		ls.mu.Unlock()
		if d == nil || d.gone() {
			dctx, cancel := context.WithTimeout(ctx, ls.b.o.DoorTimeout)
			rw, err := doors.Dial(dctx, name)
			cancel()
			if err != nil {
				continue
			}
			d = newDoor(name, rw, ls.fromDoor, ls.b.o.DoorTimeout)
			ls.mu.Lock()
			ls.doors[name] = d
			ls.mu.Unlock()
			go func() {
				<-d.closed
				ls.doorGone(d)
			}()
		}
		all = append(all, d)
	}
	return all
}

// close ends every door's connection.
func (ls *locals) close() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, d := range ls.doors {
		_ = d.rw.Close()
	}
}

// list answers the client's session/list: the hub's sessions (hub, the hub's answer; nil while the hub can't be reached) and this
// machine's doors' driven sessions, marked local; with cwd, only theirs in that folder, as ACP's filter asks. A connected station the hub
// shows already is left out here, so each session shows once.
func (ls *locals) list(ctx context.Context, id json.RawMessage, hub []byte, cwd string) {
	var whole map[string]any
	if hub == nil || json.Unmarshal(hub, &whole) != nil {
		whole = map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessions": []any{}}}
	}
	result, ok := whole["result"].(map[string]any)
	if !ok {
		// The hub refused the list: its refusal stands.
		ls.b.write(hub)
		return
	}
	sessions, _ := result["sessions"].([]any)
	doors := ls.connect(ctx)
	var onHub map[string]wire.Boundary
	if hub != nil && needsHub(doors) {
		onHub = ls.hubStations(ctx)
	}
	// Each door's session/list, all at once.
	lists := make([][]any, len(doors))
	var wg sync.WaitGroup
	for i, d := range doors {
		h := d.state()
		if h == nil || shownByHub(*h, hub != nil, onHub) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			infos, err := d.list(ctx, cwd)
			if err != nil {
				return
			}
			for _, info := range infos {
				lists[i] = append(lists[i], ls.info(d.name, *h, info))
			}
		}()
	}
	wg.Wait()
	for _, l := range lists {
		sessions = append(sessions, l...)
	}
	result["sessions"] = sessions
	data, err := json.Marshal(whole)
	if err != nil {
		ls.b.write(hub)
		return
	}
	ls.b.write(data)
}

// needsHub says whether any door is a connected station's, which the hub may show already.
func needsHub(doors []*door) bool {
	for _, d := range doors {
		if h := d.state(); h != nil && h.Boundary == wire.Connected {
			return true
		}
	}
	return false
}

// shownByHub says whether a door's sessions come from the hub already: a connected station the hub lists by its token's prefix (Spanwire
// ADR 0076). When the hub's stations couldn't be read (onHub nil) but its list could, a connected station is taken to be there; a presence
// or local station's sessions never are.
func shownByHub(h wire.Hello, hubListed bool, onHub map[string]wire.Boundary) bool {
	if h.Boundary != wire.Connected || !hubListed {
		return false
	}
	if onHub == nil {
		return true
	}
	b, ok := onHub[h.TokenPrefix]
	return ok && h.TokenPrefix != "" && b == wire.Connected
}

// hubStations are the person's stations on the hub, by token prefix, with their boundary; nil when the hub doesn't answer.
func (ls *locals) hubStations(ctx context.Context) map[string]wire.Boundary {
	ctx, cancel := context.WithTimeout(ctx, stationsWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ls.b.o.Hub, "/")+StationsPath, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+ls.b.o.Token)
	client := ls.b.o.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var body struct {
		Stations []struct {
			TokenPrefix string        `json:"tokenPrefix"`
			Boundary    wire.Boundary `json:"boundary"`
		} `json:"stations"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&body) != nil {
		return nil
	}
	out := make(map[string]wire.Boundary, len(body.Stations))
	for _, s := range body.Stations {
		out[s.TokenPrefix] = s.Boundary
	}
	return out
}

// info is a door's session, as its session/list says it, as an entry of the client's: its id local, marked local, its station named in the
// title as the hub's are.
func (ls *locals) info(doorName string, h wire.Hello, s map[string]any) map[string]any {
	id, _ := s["sessionId"].(string)
	meta, _ := s["_meta"].(map[string]any)
	title, _ := s["title"].(string)
	if title == "" {
		title = id
	}
	folder, _ := s["cwd"].(string)
	cwd := folder
	if cwd == "" || !ls.b.o.Exists(cwd) {
		cwd = ls.b.o.Home
	}
	out := map[string]any{
		"sessionId": LocalID(doorName, id),
		"cwd":       cwd,
		"title":     fmt.Sprintf("%s · %s (this machine)", title, h.Name),
		"updatedAt": s["updatedAt"],
		"_meta": map[string]any{
			MetaLocal:              true,
			MetaBoundary:           h.Boundary,
			"spanwire.app/station": h.Name,
			"spanwire.app/state":   meta["spanwire.app/state"],
			"spanwire.app/stopped": meta["spanwire.app/status"] == "stopped",
			"spanwire.app/model":   meta["spanwire.app/model"],
			"spanwire.app/folder":  folder,
		},
	}
	return out
}
