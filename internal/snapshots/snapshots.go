// Package snapshots keeps per-session file versions with the lines the agent saw or wrote, and rebases edits across versions.
package snapshots

import (
	"container/list"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/11ways/nib/internal/js"
	"github.com/11ways/nib/internal/tag"
)

// View is the text identity of one file version: LF-normalized BOM-free body, its line contents, and its tag.
type View struct {
	Key   string
	Lines []string
	Tag   string
}

// Version is a retained View; Seen is nil when edits may anchor anywhere, Known holds lines whose content the agent wrote or saw before they
// moved. Each line keeps the moment it joined, so Copy can take only what is older than its moment. A Version the store holds never changes:
// a record that adds lines replaces it.
type Version struct {
	View
	Seen, Known Lines
	// at is when the store first held this version, in Unix nanoseconds.
	at int64
}

// units is what the version's line sets cost the store, in the bytes its limit counts.
func (v *Version) units() int { return runUnits * (len(v.Seen) + len(v.Known)) }

// At is when the store first held the version.
func (v *Version) At() time.Time { return time.Unix(0, v.at) }

// Operation is how a LineEdit changes its lines.
type Operation int

const (
	Replace Operation = iota
	Before
	After
)

// Tail is the start and end of an edit that appends after whatever the last line is when applied.
const Tail = int(^uint(0) >> 2)

// LineEdit is one edit in 1-based line coordinates; see the TypeScript LineEdit for what each field means. Import is an IMPORT's name,
// which nib places among the file's imports itself, so the edit depends on no line the agent saw.
type LineEdit struct {
	Start, End int
	Operation  Operation
	Content    []string
	Edge       bool
	Block      bool
	Checks     []string
	HasChecks  bool
	Confirmed  []int
	Sub        *string
	Quoted     bool
	Opaque     bool
	// Composed marks Content nib wrote from the agent's words, as a SUB or an IMPORT does, which the agent knows only part of.
	Composed bool
	Old      []string
	Written  string
	Import   string
	// From names the lines the edit copies, which the engine puts in Content; Unheld are the offsets there of lines the agent never saw whole.
	From   *Copied
	Unheld map[int]bool
}

// Copied is the lines a FROM names: ranges of the file at Path as of Tag, or of the edit's own file and tag when Path is empty.
type Copied struct {
	Path, Tag string
	Ranges    []Range
}

// Range is lines Start to End, or with Block the block that starts at Start.
type Range struct {
	Start, End int
	Block      bool
}

const (
	// maxPaths bounds the agent and file pairs held; text is bounded by maxUnits, so it can be generous. Subagents each hold their own, and
	// nibash records every file its own commands show, so a long session reaches a few hundred quickly. maxUnits holds the versions of a
	// file at the engine's text limit with room to spare.
	maxPaths    = 4096
	maxVersions = 4
	maxUnits    = 128 * 1024 * 1024
	// maxOlder and maxOlderUnits bound the versions a history holds past its last maxVersions, so a tag from before a run of edits still
	// anchors: for a file of usual size that costs little, and they are the first to go when the store is full.
	maxOlder      = 12
	maxOlderUnits = 1024 * 1024
	// maxPast bounds the tags a history remembers of versions it dropped, so a refusal never calls one of them invented.
	maxPast = 256
	// historyUnits and runUnits charge a history for its record and each run of lines in it for the memory it takes.
	historyUnits = 1
	runUnits     = 24
	// maxForgotten bounds the evicted pairs remembered, so a refusal can say its earlier views were dropped.
	maxForgotten = 16384
)

// EvidenceMinRunes is the shortest trimmed text that, unique in a file, tells which line an anchor meant.
const EvidenceMinRunes = 8

// Limits bound a Store: the agent and file pairs it holds, the versions each always keeps, what all of it may cost, and how many versions
// before those a pair keeps as well while their texts cost no more than OlderUnits.
type Limits struct{ Paths, Versions, Units, Older, OlderUnits int }

type history struct {
	id       string
	versions []*Version
	units    int
	// forgotten is set when an earlier history of the same agent and file was evicted: lines seen before then no longer count.
	forgotten bool
	// edited is set when the agent wrote lines of the file, which gets the history a second round before eviction takes it.
	edited bool
	// past are the tags of versions dropped since, the latest last.
	past []string
}

// keep cuts h to its newest n versions and gives those dropped, their tags remembered.
func (h *history) keep(n int) []*Version {
	if len(h.versions) <= n {
		return nil
	}
	dropped := h.versions[n:]
	for i := len(dropped) - 1; i >= 0; i-- {
		if at := slices.Index(h.past, dropped[i].Tag); at >= 0 {
			h.past = slices.Delete(h.past, at, at+1)
		}
		h.past = append(h.past, dropped[i].Tag)
	}
	h.past = h.past[max(0, len(h.past)-maxPast):]
	h.versions = slices.Clone(h.versions[:n])
	return dropped
}

// sharedText is the one copy of a version's text every history holding that text uses, and how many versions hold it.
type sharedText struct {
	view View
	refs int
}

// Store holds per-session file versions with LRU eviction across all sessions and paths. It is safe for concurrent use, and so is reading
// the versions it hands out.
type Store struct {
	mu        sync.Mutex
	limits    Limits
	histories map[string]*list.Element
	order     *list.List
	units     int
	// texts are the texts the versions hold, each once: units count a text once however many agents hold it.
	texts     map[string]*sharedText
	forgotten map[string]bool
	evicted   *list.List
	taught    map[string]bool
	// doubted are the agent and file pairs whose last edit drew warnings, whose next view shows every line, as the agent's picture of the
	// file may be off; a view that records seen lines alone ends it.
	doubted map[string]bool
	// cleared is the latest moment each session's context was dropped, in Unix nanoseconds, so a drop told again is applied once.
	cleared map[string]int64
	// Now is the wall clock lines are stamped with when they become seen or known; it must be comparable with other processes' clocks, as a
	// fork's moment comes from its harness. Set it before first use.
	Now func() time.Time
	// durable keeps what sessions with a lasting key saw across restarts; nil keeps nothing.
	durable *durable
}

// NewStore makes a store with nib's default limits.
func NewStore() *Store {
	return NewStoreWith(Limits{maxPaths, maxVersions, maxUnits, maxOlder, maxOlderUnits})
}

// NewStoreWith makes a store with the given limits.
func NewStoreWith(limits Limits) *Store {
	return &Store{limits: limits, histories: map[string]*list.Element{}, order: list.New(), texts: map[string]*sharedText{}, forgotten: map[string]bool{}, evicted: list.New(), taught: map[string]bool{}, doubted: map[string]bool{}, cleared: map[string]int64{}, Now: time.Now}
}

func id(session, path string) string { return session + "\x00" + path }

// Record makes view the most recent version and unions seen and known into its line sets; a nil seen leaves Seen as it is. A line keeps the
// moment it first joined a set. A view new to the history, when seen is given, starts with what the agent held of the newest version before
// it, however the file changed: a line that kept its number and text stays seen, one that moved is known content a ~ check anchors, each
// with its first moment, so dropping a context later drops them alike.
func (s *Store) Record(session, path string, view View, seen, known []int) *Version {
	var inherited *carried
	if seen != nil {
		inherited = s.carry(session, path, view)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now().UnixNano()
	key := id(session, path)
	h := &history{id: key, forgotten: s.forgotten[key]}
	delete(s.forgotten, key)
	if seen != nil && known == nil {
		delete(s.doubted, key)
	}
	if element, ok := s.histories[key]; ok {
		h = element.Value.(*history)
		s.order.Remove(element)
		delete(s.histories, key)
		s.units -= h.units
	}
	version := &Version{View: view, at: now}
	var replaced []*Version
	if i := slices.IndexFunc(h.versions, func(v *Version) bool { return v.Key == view.Key }); i >= 0 {
		held := h.versions[i]
		version.at, version.Seen, version.Known = held.at, held.Seen, held.Known
		h.versions = slices.Delete(h.versions, i, i+1)
		replaced = append(replaced, held)
	} else {
		// A version recorded since the diff is the newer basis, and its lines were not carried.
		if inherited != nil && len(h.versions) > 0 && h.versions[0].Key == inherited.from {
			version.Seen, version.Known = inherited.seen, inherited.known
		}
		// The first version of a file since the server started takes up what the agent saw of it before a restart.
		if seen != nil && len(h.versions) == 0 {
			s.restore(session, path, version)
		}
	}
	if seen != nil {
		version.Seen = version.Seen.with(seen, now)
	}
	if known != nil {
		version.Known = version.Known.with(known, now)
	}
	h.versions = append([]*Version{version}, h.versions...)
	replaced = append(replaced, h.keep(s.retained(h.versions))...)
	// The new version takes its text before the one it replaces lets go of it.
	s.share(version)
	s.unshare(replaced...)
	h.edited = h.edited || len(known) > 0
	s.histories[key] = s.order.PushBack(h)
	s.charge(h)
	s.evict()
	s.changed(session)
	return version
}

// retained is how many of versions, newest first, a history keeps.
func (s *Store) retained(versions []*Version) int {
	units := 0
	for i := s.limits.Versions; i < len(versions); i++ {
		units += textUnits(versions[i].Key)
		if i >= s.limits.Versions+s.limits.Older || units > s.limits.OlderUnits {
			return i
		}
	}
	return len(versions)
}

// textUnits is what holding a text costs.
func textUnits(text string) int { return js.Len(text) * 2 }

// charge counts what h holds beside its texts, which share counts.
func (s *Store) charge(h *history) {
	h.units = historyUnits + len(h.past)
	for _, v := range h.versions {
		h.units += v.units()
	}
	s.units += h.units
}

// carried are the lines of a newest version that hold for a new view, with the moments they joined their sets.
type carried struct {
	from        string
	seen, known Lines
}

// carry is what the agent held of the newest version of path that still holds for view, or nil when view is not new or nothing restricts the
// newest version; it diffs outside the lock, as Held does.
func (s *Store) carry(session, path string, view View) *carried {
	s.mu.Lock()
	element, ok := s.histories[id(session, path)]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	versions := element.Value.(*history).versions
	if len(versions) == 0 || versions[0].Seen == nil || slices.ContainsFunc(versions, func(v *Version) bool { return v.Key == view.Key }) {
		s.mu.Unlock()
		return nil
	}
	newest := versions[0]
	s.mu.Unlock()
	mapping, ok := LineMap(newest.Lines, view.Lines)
	if !ok {
		return nil
	}
	// A diff keeps the order of the lines it maps, so each set is built ascending.
	kept, moved, known := Lines{}, Lines{}, Lines{}
	for old, at := range newest.Seen.All() {
		if now, ok := mapping.At(old); ok {
			if now == old {
				kept = kept.push(Run{now, now, at})
			}
			moved = moved.push(Run{now, now, at})
		}
	}
	for old, at := range newest.Known.All() {
		if now, ok := mapping.At(old); ok {
			known = known.push(Run{now, now, at})
		}
	}
	return &carried{from: newest.Key, seen: slices.Clip(kept), known: union(moved, known)}
}

// share charges the store for the text of a version not yet handed out, once however many hold it, and makes the version hold the one copy
// of its text; unshare releases it.
func (s *Store) share(v *Version) {
	t, ok := s.texts[v.Key]
	if !ok {
		t = &sharedText{view: v.View}
		s.texts[v.Key] = t
		s.units += textUnits(v.Key)
	}
	t.refs++
	v.View.Key, v.View.Lines = t.view.Key, t.view.Lines
}

func (s *Store) unshare(versions ...*Version) {
	for _, v := range versions {
		if t, ok := s.texts[v.Key]; ok {
			if t.refs--; t.refs == 0 {
				delete(s.texts, v.Key)
				s.units -= textUnits(v.Key)
			}
		}
	}
}

// evict drops least recently used histories until the store is within its limits, remembering which; one of a file the agent wrote lines of
// goes to the back once first, so an agent's own files outlast what other agents only read since. The versions a history holds past the
// ones it always keeps go before any history does.
func (s *Store) evict() {
	for element := s.order.Front(); element != nil && s.units > s.limits.Units; element = element.Next() {
		if h := element.Value.(*history); len(h.versions) > s.limits.Versions {
			s.units -= h.units
			s.unshare(h.keep(s.limits.Versions)...)
			s.charge(h)
		}
	}
	for len(s.histories) > s.limits.Paths || s.units > s.limits.Units {
		oldest := s.order.Front()
		if oldest == nil {
			break
		}
		old := oldest.Value.(*history)
		if old.edited {
			old.edited = false
			s.order.MoveToBack(oldest)
			continue
		}
		s.units -= old.units
		s.unshare(old.versions...)
		s.order.Remove(oldest)
		delete(s.histories, old.id)
		s.forgotten[old.id] = true
		s.evicted.PushBack(old.id)
	}
	for s.evicted.Len() > maxForgotten {
		delete(s.forgotten, s.evicted.Remove(s.evicted.Front()).(string))
	}
}

// Issued reports whether session was shown path under tagValue in a version the store dropped since, to keep newer ones.
func (s *Store) Issued(session, path, tagValue string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	element, ok := s.histories[id(session, path)]
	return ok && slices.Contains(element.Value.(*history).past, tagValue)
}

// Forgotten reports whether the store dropped an earlier history of session's views of path, so lines seen before then no longer count.
func (s *Store) Forgotten(session, path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if element, ok := s.histories[id(session, path)]; ok {
		return element.Value.(*history).forgotten
	}
	return s.forgotten[id(session, path)]
}

// Doubt marks that session's last edit of path drew warnings, so its next view shows every line.
func (s *Store) Doubt(session, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doubted[id(session, path)] = true
}

// Doubted reports whether session's last edit of path drew warnings that no view since answered.
func (s *Store) Doubted(session, path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doubted[id(session, path)]
}

// Teach reports whether session has not yet been taught lesson, and marks it taught: a hint a response gives each agent once.
func (s *Store) Teach(session, lesson string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := id(session, lesson)
	if s.taught[key] {
		return false
	}
	s.taught[key] = true
	return true
}

// Taught reports whether session was taught lesson, without teaching it.
func (s *Store) Taught(session, lesson string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taught[id(session, lesson)]
}

// Forget drops every line session saw or knew before moment, and every lesson it was taught, as its harness compacted or cleared the agent's
// context then; a version left with no line seen still restricts edits, so nothing seen before the moment anchors one without being shown
// again. It reports whether moment is later than the last one given for session; an earlier or equal one changes nothing.
func (s *Store) Forget(session string, moment time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := moment.UnixNano()
	if at <= s.cleared[session] {
		return false
	}
	s.cleared[session] = at
	prefix := session + "\x00"
	for element := s.order.Front(); element != nil; element = element.Next() {
		h := element.Value.(*history)
		if !strings.HasPrefix(h.id, prefix) {
			continue
		}
		// New versions rather than changed ones, so a call already holding the old ones reads them unchanged.
		s.units -= h.units
		for i, v := range h.versions {
			kept := &Version{View: v.View, at: v.at, Seen: v.Seen.after(at), Known: v.Known.after(at)}
			if kept.Seen == nil {
				kept.Seen = Lines{}
			}
			h.versions[i] = kept
		}
		s.charge(h)
	}
	for key := range s.taught {
		if strings.HasPrefix(key, prefix) {
			delete(s.taught, key)
		}
	}
	s.changed(session)
	return true
}

// latest are the versions a history always keeps, the ones what an agent holds is worked out from.
func (s *Store) latest(versions []*Version) []*Version {
	return versions[:min(len(versions), s.limits.Versions)]
}

// Held maps each line of current that session saw in full in one of the latest versions, and that has not changed since, to its number in
// that version, the newest such version first, and each line it knows only the content of (shown by a plain read, or seen before it moved)
// to 0; a version whose diff to current times out adds none. It diffs outside the store's lock, so it is safe beside concurrent records.
func (s *Store) Held(session, path string, current View) map[int]int {
	var versions []*Version
	s.mu.Lock()
	if element, ok := s.histories[id(session, path)]; ok {
		versions = slices.Clone(s.latest(element.Value.(*history).versions))
	}
	s.mu.Unlock()
	held := map[int]int{}
	mappings := map[string]Mapping{}
	place := func(v *Version, lines Lines, from func(old int) int) {
		if len(lines) == 0 {
			return
		}
		if v.Key == current.Key {
			for line := range lines.within(len(current.Lines)).All() {
				if _, ok := held[line]; !ok && line >= 1 {
					held[line] = from(line)
				}
			}
			return
		}
		mapping, cached := mappings[v.Key]
		if !cached {
			if m, ok := LineMap(v.Lines, current.Lines); ok {
				mapping = m
			}
			mappings[v.Key] = mapping
		}
		for old := range lines.All() {
			if now, ok := mapping.At(old); ok {
				if _, taken := held[now]; !taken {
					held[now] = from(old)
				}
			}
		}
	}
	// Lines seen with their numbers go first, whatever version saw them, so a line known only by content never hides where it was seen.
	for _, v := range versions {
		place(v, v.Seen, func(old int) int { return old })
	}
	for _, v := range versions {
		place(v, v.Known, func(int) int { return 0 })
	}
	return held
}

// SeenMoments is when session saw each of lines whole in the version current is, in Unix nanoseconds, from the moments that version keeps
// for its own and carried lines; ok is false when it holds no such version or a line has no moment there.
func (s *Store) SeenMoments(session, path string, current View, lines []int) (moments map[int]int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	element, found := s.histories[id(session, path)]
	if !found || len(lines) == 0 {
		return nil, false
	}
	for _, v := range element.Value.(*history).versions {
		if v.Key != current.Key {
			continue
		}
		moments = make(map[int]int64, len(lines))
		for _, line := range lines {
			at, ok := v.Seen.At(line)
			if !ok {
				return nil, false
			}
			moments[line] = at
		}
		return moments, true
	}
	return nil, false
}

// Copy makes session to's versions copies of session from's as they were just before asOf, each as recently used as its original, replacing
// any to had; the zero asOf copies them as they are. A version the store first held at or after asOf is left out, and so is a path left with
// none. Lines keep the moments they became seen or known, so a later Copy from to filters them alike. Later records to either session never
// reach the other.
func (s *Store) Copy(from, to string, asOf time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if from == to {
		return
	}
	moment := int64(math.MaxInt64)
	if !asOf.IsZero() {
		moment = asOf.UnixNano()
	}
	source, target := from+"\x00", to+"\x00"
	var originals []*list.Element
	for element := s.order.Front(); element != nil; {
		next := element.Next()
		h := element.Value.(*history)
		switch {
		case strings.HasPrefix(h.id, target):
			s.units -= h.units
			s.unshare(h.versions...)
			s.order.Remove(element)
			delete(s.histories, h.id)
		case strings.HasPrefix(h.id, source):
			originals = append(originals, element)
		}
		element = next
	}
	for _, element := range originals {
		h := element.Value.(*history)
		copied := &history{id: target + h.id[len(source):], edited: h.edited, past: slices.Clone(h.past)}
		for _, v := range h.versions {
			if v.at >= moment {
				continue
			}
			version := &Version{View: v.View, at: v.at, Seen: v.Seen.before(moment), Known: v.Known.before(moment)}
			s.share(version)
			copied.versions = append(copied.versions, version)
		}
		if len(copied.versions) == 0 {
			continue
		}
		s.histories[copied.id] = s.order.InsertAfter(copied, element)
		s.charge(copied)
	}
	s.evict()
}

// Versions are the retained versions, newest first; asking refreshes recency.
func (s *Store) Versions(session, path string) []*Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	element, ok := s.histories[id(session, path)]
	if !ok {
		return nil
	}
	s.order.MoveToBack(element)
	return slices.Clone(element.Value.(*history).versions)
}

// Origins are the other paths this session issued tag for, oldest first.
func (s *Store) Origins(session, tagValue, except string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := session + "\x00"
	var found []string
	for element := s.order.Front(); element != nil; element = element.Next() {
		h := element.Value.(*history)
		if !strings.HasPrefix(h.id, prefix) || h.id == prefix+except {
			continue
		}
		for _, v := range h.versions {
			if v.Tag == tagValue {
				found = append(found, h.id[len(prefix):])
				break
			}
		}
	}
	return found
}

// SeenAs are the lines this session saw of the text key under paths other than except, as when a worktree or a copy holds the same file;
// the text being the same, those lines are the ones it shows.
func (s *Store) SeenAs(session, key, except string) map[int]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := session + "\x00"
	seen := map[int]bool{}
	for element := s.order.Front(); element != nil; element = element.Next() {
		h := element.Value.(*history)
		if !strings.HasPrefix(h.id, prefix) || h.id == prefix+except {
			continue
		}
		for _, v := range h.versions {
			if v.Key != key {
				continue
			}
			// A version with no Seen set lets edits anchor anywhere, so all its lines count.
			if v.Seen == nil {
				for line := 1; line <= len(v.Lines); line++ {
					seen[line] = true
				}
			}
			for line := range v.Seen.All() {
				seen[line] = true
			}
		}
	}
	return seen
}

// Cleared is the moment session's harness last compacted or cleared its context, as Forget was told it; zero when never.
func (s *Store) Cleared(session string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at := s.cleared[session]; at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

// Paths lists the paths this session has versions of.
func (s *Store) Paths(session string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := session + "\x00"
	var found []string
	for element := s.order.Front(); element != nil; element = element.Next() {
		if h := element.Value.(*history); strings.HasPrefix(h.id, prefix) {
			found = append(found, h.id[len(prefix):])
		}
	}
	return found
}

// NewView builds the view of an LF-normalized, BOM-free body split into lines.
func NewView(body string, lines []string) View {
	return View{Key: strings.ReplaceAll(body, "\r\n", "\n"), Lines: lines, Tag: tag.Of(body)}
}

// AnchorLines are the lines an edit depends on: the whole replaced range, or the insertion neighbour.
func AnchorLines(edit LineEdit) []int {
	if edit.Edge {
		return nil
	}
	if edit.Operation != Replace {
		return []int{edit.Start}
	}
	lines := make([]int, 0, max(0, edit.End-edit.Start+1))
	for line := edit.Start; line <= edit.End; line++ {
		lines = append(lines, line)
	}
	return lines
}

// Unverified are the anchor lines version does not let these edits use, sorted.
func Unverified(version *Version, edits []LineEdit) []int {
	if version.Seen == nil {
		return nil
	}
	lines := map[int]bool{}
	for _, edit := range edits {
		if edit.Edge || edit.Quoted {
			continue
		}
		confirmed := map[int]bool{}
		for _, line := range edit.Confirmed {
			confirmed[line] = true
		}
		if edit.Operation != Replace {
			if !version.Seen.Has(edit.Start) && !confirmed[edit.Start] {
				lines[edit.Start] = true
			}
			continue
		}
		for line := edit.Start; line <= edit.End; line++ {
			if version.Seen.Has(line) {
				continue
			}
			end := line == edit.Start || line == edit.End
			if !version.Known.Has(line) || (end && !confirmed[line]) {
				lines[line] = true
			}
		}
	}
	return sortedKeys(lines)
}

func sortedKeys(set map[int]bool) []int {
	keys := make([]int, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func duplicates(lines []string) map[string]bool {
	seen := map[string]bool{}
	repeated := map[string]bool{}
	for _, line := range lines {
		if seen[line] {
			repeated[line] = true
		}
		seen[line] = true
	}
	return repeated
}

// Port of oh-my-pi validate_context: every anchor needs a neighbour that moved by the same offset.
func contextHolds(previous, current []string, mapping Mapping, anchors []int) bool {
	previousRepeated := duplicates(previous)
	currentRepeated := duplicates(current)
	set := map[int]bool{}
	for _, a := range anchors {
		set[a] = true
	}
	sorted := sortedKeys(set)
	for index := 0; index < len(sorted); {
		last := index
		for last+1 < len(sorted) && sorted[last+1] == sorted[last]+1 {
			last++
		}
		before, hasBefore := sorted[index]-1, sorted[index] > 1
		after, hasAfter := sorted[last]+1, sorted[last] < len(previous)
		for _, line := range sorted[index : last+1] {
			mapped, ok := mapping.At(line)
			if !ok {
				return false
			}
			offset := mapped - line
			moved := func(neighbour int, has bool) bool {
				if !has {
					return false
				}
				target, ok := mapping.At(neighbour)
				return ok && target == neighbour+offset
			}
			if !previousRepeated[previous[line-1]] && !currentRepeated[current[mapped-1]] {
				if !moved(before, hasBefore) && !moved(after, hasAfter) {
					return false
				}
			} else {
				if !hasBefore && !hasAfter {
					return false
				}
				if hasBefore && !moved(before, true) {
					return false
				}
				if hasAfter && !moved(after, true) {
					return false
				}
			}
		}
		index = last + 1
	}
	return true
}

// ResolveEdges pins tail edges to the last line of a file with length lines.
func ResolveEdges(edits []LineEdit, length int) []LineEdit {
	resolved := make([]LineEdit, len(edits))
	for i, edit := range edits {
		if edit.Edge {
			edit.Start, edit.End = length, length
		}
		resolved[i] = edit
	}
	return resolved
}

// RemapEdits rebases edits authored against previous onto current when each edit's anchors moved by one offset of their own, as lines an
// edit in between left unchanged do; moved says whether any did, and ok is false when an anchor changed or its context does not hold.
func RemapEdits(previous *Version, current []string, edits []LineEdit) (moved bool, remapped []LineEdit, ok bool) {
	var anchors []int
	for _, edit := range edits {
		anchors = append(anchors, AnchorLines(edit)...)
	}
	if len(anchors) == 0 {
		return false, ResolveEdges(edits, len(current)), true
	}
	mapping, ok := LineMap(previous.Lines, current)
	if !ok || !contextHolds(previous.Lines, current, mapping, anchors) {
		return false, nil, false
	}
	shifted := make([]LineEdit, len(edits))
	for i, edit := range edits {
		offsets := map[int]bool{}
		for _, line := range AnchorLines(edit) {
			target, ok := mapping.At(line)
			if !ok {
				return false, nil, false
			}
			offsets[target-line] = true
		}
		// A replaced range must still be one stretch: lines inserted inside it would be replaced too.
		if len(offsets) > 1 {
			return false, nil, false
		}
		for offset := range offsets {
			edit.Start += offset
			edit.End += offset
			moved = moved || offset != 0
		}
		shifted[i] = edit
	}
	return moved, ResolveEdges(shifted, len(current)), true
}

// UniqueEvidence is line's trimmed text, and whether that is long enough to tell which line is meant (EvidenceMinRunes) and on no other line.
func UniqueEvidence(lines []string, line int) (string, bool) {
	if line < 1 || line > len(lines) {
		return "", false
	}
	content := js.Trim(lines[line-1])
	if content == "" || utf8.RuneCountInString(content) < EvidenceMinRunes {
		return "", false
	}
	count := 0
	for _, other := range lines {
		if js.Trim(other) == content {
			count++
		}
	}
	return content, count == 1
}

func identifier(r rune, ok bool) bool {
	return ok && (unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_')
}

// carries is token-bounded containment: "foo(bar)" is not carried by "foo(bar_baz)".
func carries(line, evidence string) bool {
	first, _ := utf8.DecodeRuneInString(evidence)
	lastRune, _ := utf8.DecodeLastRuneInString(evidence)
	startsWord := identifier(first, evidence != "")
	endsWord := identifier(lastRune, evidence != "")
	for from := 0; ; {
		at := strings.Index(line[from:], evidence)
		if at < 0 {
			return false
		}
		at += from
		before, _ := utf8.DecodeLastRuneInString(line[:at])
		after, _ := utf8.DecodeRuneInString(line[at+len(evidence):])
		if !(startsWord && identifier(before, at > 0)) && !(endsWord && identifier(after, at+len(evidence) < len(line))) {
			return true
		}
		from = at + 1
	}
}

// RescueShifted are the unseen replace anchors that a shift-aware reading accepts (port of oh-my-pi rescue_shifted_anchors).
func RescueShifted(versions []*Version, current View, edits []LineEdit, unseen map[int]bool) map[int]bool {
	var images []func(int) bool
	for _, version := range versions[:min(len(versions), maxVersions)] {
		if len(version.Seen) == 0 {
			continue
		}
		v := version
		if v.Key == current.Key {
			images = append(images, func(line int) bool { return v.Seen.Has(line) })
			continue
		}
		forward, _ := LineMap(v.Lines, current.Lines)
		backward := forward.Back()
		images = append(images, func(line int) bool {
			before, ok := backward.At(line)
			return ok && v.Seen.Has(before)
		})
	}
	rescued := map[int]bool{}
	for _, edit := range edits {
		if edit.Operation != Replace || len(edit.Content) == 0 {
			continue
		}
		var pending []int
		for _, line := range AnchorLines(edit) {
			if unseen[line] {
				pending = append(pending, line)
			}
		}
		if len(pending) == 0 {
			continue
		}
		head, ok := UniqueEvidence(current.Lines, pending[0])
		headAt := -1
		if ok {
			headAt = slices.IndexFunc(edit.Content, func(line string) bool { return carries(line, head) })
		}
		if headAt < 0 {
			continue
		}
		if len(pending) > 1 {
			tail, ok := UniqueEvidence(current.Lines, pending[len(pending)-1])
			if !ok {
				continue
			}
			lastAt := -1
			for i := len(edit.Content) - 1; i >= 0; i-- {
				if carries(edit.Content[i], tail) {
					lastAt = i
					break
				}
			}
			if lastAt < headAt {
				continue
			}
		}
		all := true
		for _, line := range pending {
			if !slices.ContainsFunc(images, func(seen func(int) bool) bool { return seen(line) }) {
				all = false
				break
			}
		}
		if all {
			for _, line := range pending {
				rescued[line] = true
			}
		}
	}
	return rescued
}
