package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type lightAnswer struct {
	Thread struct {
		ThreadDetail
		Light *ThreadLight `json:"light"`
	} `json:"thread"`
}

func longThread(n int) ThreadDetail {
	td := ThreadDetail{ThreadSummary: ThreadSummary{ID: "thr-light", Title: "Long", Status: "idle", Bucket: BucketReady, Agent: AgentClaude, UpdatedAt: "2026-12-29T10:00:00Z", CreatedAt: "2026-12-29T09:00:00Z"}}
	for i := range n {
		td.Turns = append(td.Turns, Turn{
			ID: fmt.Sprintf("turn-%d", i), Index: i, Prompt: "do it", AssistantMD: strings.Repeat("words ", 200),
			CreatedAt: "2026-12-29T09:00:00Z", EditedFiles: []string{},
			Steps: []ToolStep{
				{ID: fmt.Sprintf("s%d-a", i), Kind: "bash", Label: "Run server", Command: "npm start", Output: fmt.Sprintf("turn %d on http://localhost:5173 ", i) + strings.Repeat("log ", 3000), Status: "ok"},
				{ID: fmt.Sprintf("s%d-b", i), Kind: "edit", Label: "Edit a.go", OldString: strings.Repeat("same\n", 300) + "old\n", NewString: strings.Repeat("same\n", 300) + "new\nmore\n", Status: "ok"},
				{ID: fmt.Sprintf("s%d-c", i), Kind: "bash", Label: "Run ls", Output: "short", Status: "ok"},
			},
		})
	}
	return td
}

// lightServer runs a server over a directory of threads, as a daemon that has
// just started.
func lightServer(t *testing.T, dir, secrets string) (*Server, string, func(string, map[string]string) *httptest.ResponseRecorder) {
	t.Helper()
	srv := NewServer(Config{Addr: "127.0.0.1:4173", HomeDir: t.TempDir(), RepoRoot: t.TempDir(), ThreadsDir: dir, AttachmentDir: t.TempDir(), SecretsDir: secrets, NoGuestdRelay: true})
	t.Cleanup(srv.Close)
	m := srv.fleet.LocalSlug()
	return srv, m, func(path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+m+"/threads/thr-light"+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}
}

func saveLong(t *testing.T, dir string, n int) {
	t.Helper()
	s := NewThreadStore(dir)
	td := longThread(n)
	if err := s.SaveThread(persistedThreadRecord{Detail: td}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex([]ThreadSummary{td.ThreadSummary}); err != nil {
		t.Fatal(err)
	}
}

func readLight(t *testing.T, w *httptest.ResponseRecorder) lightAnswer {
	t.Helper()
	var a lightAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || a.Thread.Light == nil {
		t.Fatalf("status %d, err %v: %.300s", w.Code, err, w.Body.String())
	}
	return a
}

func TestLightThreadSendsTheNewestTurnsAndWhatIsNew(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 60)
	srv, m, get := lightServer(t, dir, "")
	srv.runner.loadThreadOnce(srv.runner.store, m, "thr-light")

	first := readLight(t, get("?view=light", nil))
	l := first.Thread.Light
	if len(first.Thread.Turns) != 60 || l.Total != 60 || l.From != 0 || l.Stubs != 60-lightTailTurns {
		t.Fatalf("light = %+v with %d turns", l, len(first.Thread.Turns))
	}
	last := first.Thread.Turns[59]
	if o := last.Steps[0].Omitted; o == nil || last.Steps[0].Output != "" || !reflect.DeepEqual(o.Ports, []int{5173}) || o.Fields[0] != "output" {
		t.Errorf("bash step = %+v", last.Steps[0])
	}
	if o := last.Steps[1].Omitted; o == nil || o.Added != 2 || o.Removed != 1 {
		t.Errorf("edit step left out %+v, want 2 added and 1 removed", o)
	}
	if last.Steps[2].Output != "short" || last.Steps[2].Omitted != nil {
		t.Errorf("a short step lost its text: %+v", last.Steps[2])
	}

	mark := fmt.Sprintf(`"%d.%s"`, l.Mark.N, l.Mark.H)
	same := readLight(t, get("?view=light", map[string]string{"If-None-Match": mark}))
	if same.Thread.Light.From != 60 || len(same.Thread.Turns) != 0 || same.Thread.Title != "Long" {
		t.Errorf("an unchanged thread sent %d turns from %d", len(same.Thread.Turns), same.Thread.Light.From)
	}

	// A new turn alone goes out; a change to an old one is noticed.
	k := threadKey(m, "thr-light")
	srv.runner.mu.Lock()
	td := srv.runner.managed[k]
	td.Turns = append(td.Turns, Turn{ID: "turn-60", Index: 60, Prompt: "next", Streaming: true})
	srv.runner.mu.Unlock()
	next := readLight(t, get("?view=light&have="+strings.Trim(mark, `"`), nil))
	if next.Thread.Light.From != 60 || len(next.Thread.Turns) != 1 || next.Thread.Light.Mark.N != 60 {
		t.Errorf("after a new turn: %+v, %d turns", next.Thread.Light, len(next.Thread.Turns))
	}
	srv.runner.mu.Lock()
	td.Turns[3].Steps[0].Status = "error"
	srv.runner.mu.Unlock()
	if got := readLight(t, get("?view=light", map[string]string{"If-None-Match": mark})); got.Thread.Light.From != 0 {
		t.Error("a changed old turn was not noticed")
	}
}

func TestThreadTurnsHaveAllTheText(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 5)
	_, _, get := lightServer(t, dir, "")
	var got struct {
		Turns []Turn `json:"turns"`
		Total int    `json:"total"`
	}
	if err := json.Unmarshal(get("/turns?from=2&to=9", nil).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 5 || len(got.Turns) != 3 || got.Turns[0].ID != "turn-2" ||
		got.Turns[0].Steps[0].Output != longThread(5).Turns[2].Steps[0].Output || got.Turns[0].Steps[0].Omitted != nil {
		t.Errorf("turns = %d of %d", len(got.Turns), got.Total)
	}
	for _, q := range []string{"", "?from=a&to=2", "?from=3&to=1", "?from=-1&to=1"} {
		if w := get("/turns"+q, nil); w.Code != http.StatusBadRequest {
			t.Errorf("turns%s answered %d", q, w.Code)
		}
	}
}

func TestTurnsAnswerIsBounded(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 400)
	srv, m, _ := lightServer(t, dir, "")
	next, asked := 400, 0
	for next > 0 {
		got, err := srv.runner.ThreadTurns(context.Background(), m, "thr-light", 0, next, false)
		if err != nil || len(got.Turns) == 0 || got.From+len(got.Turns) != next {
			t.Fatalf("turns up to %d: %d from %d, %v", next, len(got.Turns), got.From, err)
		}
		size := 0
		for _, raw := range got.Turns {
			size += len(raw)
		}
		if size > turnsAnswerBytes*5/4 {
			t.Fatalf("an answer of %d bytes", size)
		}
		next, asked = got.From, asked+1
	}
	if asked < 3 {
		t.Errorf("%d answers for 400 turns: nothing was held back", asked)
	}
}

func TestStepsAndFind(t *testing.T) {
	const secret = "zq9-late-secret-value-4471"
	dir, secrets := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "S"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewThreadStore(dir)
	td := longThread(20)
	td.Turns[7].Steps[0].Output += " Needle " + secret
	td.Turns[3].Steps[0].Substeps = []ToolStep{{ID: "deep", Output: strings.Repeat("y ", 900) + "needle"}}
	if err := s.SaveThread(persistedThreadRecord{Detail: td}); err != nil {
		t.Fatal(err)
	}
	_ = s.SaveIndex([]ThreadSummary{td.ThreadSummary})
	_, _, get := lightServer(t, dir, secrets)

	var steps struct {
		Steps []ToolStep `json:"steps"`
	}
	body := get("/steps?turn=turn-7&id=s7-a&id=s7-c&id=nope", nil).Body.String()
	if err := json.Unmarshal([]byte(body), &steps); err != nil || len(steps.Steps) != 2 {
		t.Fatalf("steps: %v, %.200s", err, body)
	}
	if !strings.Contains(steps.Steps[0].Output, "Needle") || strings.Contains(body, secret) {
		t.Error("a step lacks its text or has the secret")
	}

	find := func(q string) (ids []string) {
		var got struct {
			Steps []foundStep `json:"steps"`
		}
		w := get("/find?"+q, nil)
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatalf("find %s: %d %.200s", q, w.Code, w.Body.String())
		}
		for _, f := range got.Steps {
			ids = append(ids, f.TurnID+"/"+f.Step.ID)
		}
		return ids
	}
	for q, want := range map[string][]string{
		"q=needle":         {"turn-3/s3-a", "turn-7/s7-a"},
		"q=needle&case=1":  {"turn-3/s3-a"},
		"q=NEED.E&regex=1": {"turn-3/s3-a", "turn-7/s7-a"},
		"q=late-secret":    nil, // it is in no text that anybody gets
		"q=turn+9+on":      {"turn-9/s9-a"},
		"q=":               nil,
	} {
		if got := find(q); !reflect.DeepEqual(got, want) {
			t.Errorf("find %s = %v, want %v", q, got, want)
		}
	}
	if w := get("/find?q=(&regex=1", nil); w.Code != http.StatusBadRequest {
		t.Errorf("a broken pattern answered %d", w.Code)
	}
}

// A daemon that has just started answers from the side file, with the same words
// and the same mark as from the thread, and never from one that is out of date.
func TestLightThreadFromTheSideFile(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 60)
	side := filepath.Join(dir, "light", "thr-light.bin")
	srv, m, get := lightServer(t, dir, "")
	srv.runner.loadThreadOnce(srv.runner.store, m, "thr-light")
	warm := readLight(t, get("?view=light", nil))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(side); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no side file was written")
		}
	}

	srv, m, get = lightServer(t, dir, "")
	have := ThreadMark{}
	raw, ok := srv.runner.lightFromDisk(srv.runner.store, m, "thr-light", have)
	if !ok {
		t.Fatal("the side file was not used")
	}
	var cold lightAnswer
	if err := json.Unmarshal(raw, &cold); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cold, warm) {
		t.Errorf("cold and warm answers differ:\n%+v\n%+v", cold.Thread.Light, warm.Thread.Light)
	}
	readLight(t, get("?view=light", nil))

	// Another daemon wrote the thread: the side file is of the version before.
	saveLong(t, dir, 61)
	srv, m, _ = lightServer(t, dir, "")
	if _, ok := srv.runner.lightFromDisk(srv.runner.store, m, "thr-light", have); ok {
		t.Error("an old side file was used")
	}
	if err := os.WriteFile(side, []byte{0, 0, 0, 9, 'x'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.runner.lightFromDisk(srv.runner.store, m, "thr-light", have); ok {
		t.Error("a cut side file was used")
	}

	srv.runner.store.DeleteThread("thr-light")
	if _, err := os.Stat(side); !os.IsNotExist(err) {
		t.Error("the side file outlived its thread")
	}
}

// A big thread with no side file is answered from its newest turns, which say the
// same as they do once the whole thread is read.
func TestLightThreadFromTheThreadFile(t *testing.T) {
	dir := t.TempDir()
	s := NewThreadStore(dir)
	td := longThread(60)
	td.Turns[59].Prompt = `a "turns":[ in a string, a \" and a }]`
	td.Turns[59].Steps[0].Status = "running" // its daemon died
	td.Queue = []QueuedMessage{{ID: "q", Text: "later"}}
	if err := s.SaveThread(persistedThreadRecord{Detail: td}); err != nil {
		t.Fatal(err)
	}
	_ = s.SaveIndex([]ThreadSummary{td.ThreadSummary})
	srv, m, get := lightServer(t, dir, "")
	raw, ok := srv.runner.lightFromThreadFile(srv.runner.store, m, "thr-light")
	if !ok {
		t.Fatal("no answer from the thread file")
	}
	var first lightAnswer
	if err := json.Unmarshal(raw, &first); err != nil {
		t.Fatal(err)
	}
	if first.Thread.Light.Mark.N != 0 || first.Thread.Light.Stubs == 0 {
		t.Errorf("light = %+v", first.Thread.Light)
	}
	if !srv.runner.loadThreadOnce(srv.runner.store, m, "thr-light") {
		t.Fatal("the thread did not load")
	}
	whole := readLight(t, get("?view=light", nil))
	if !reflect.DeepEqual(first.Thread.Turns, whole.Thread.Turns) || !reflect.DeepEqual(first.Thread.Queue, whole.Thread.Queue) {
		t.Error("the newest turns differ from those of the whole thread")
	}
}

func TestBigThreadFilesReadTheSame(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 400) // over bigThread
	s := NewThreadStore(dir)
	p, _ := s.threadPath("thr-light")
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) < bigThread {
		t.Fatalf("%d bytes, %v", len(raw), err)
	}
	var slow, fast persistedThreadRecord
	if err := s.decode(p, raw, &slow); err != nil {
		t.Fatal(err)
	}
	if !s.decodeBig(p, raw, &fast) || !reflect.DeepEqual(slow, fast) {
		t.Error("a big file reads differently side by side")
	}
	// What a newer daemon wrote stays with the file (I-2705).
	newer := bytes.Replace(raw, []byte(`"index":7,`), []byte(`"index":7,"from_the_future":1,`), 1)
	if s.decodeBig(p, newer, &fast) {
		t.Error("an unknown field was dropped without a word")
	}
	if s.decodeBig(p, raw[:len(raw)-40], &fast) {
		t.Error("a cut file was read")
	}
}

// A thread from before side files gets one with no person opening it, and is not
// kept in memory for it.
func TestMakeLightFiles(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 60)
	srv, m, get := lightServer(t, dir, "")
	srv.runner.makeLightFiles(context.Background(), srv.runner.store)
	srv.runner.mu.Lock()
	_, managed := srv.runner.managed[threadKey(m, "thr-light")]
	srv.runner.mu.Unlock()
	if managed {
		t.Error("the thread stayed in memory")
	}
	raw, ok := srv.runner.lightFromDisk(srv.runner.store, m, "thr-light", ThreadMark{})
	if !ok {
		t.Fatal("no side file was made")
	}
	var cold lightAnswer
	if err := json.Unmarshal(raw, &cold); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.runner.loadPersistedIntoManaged(srv.runner.store, m, "thr-light"); !ok {
		t.Fatal("the thread did not load")
	}
	if warm := readLight(t, get("?view=light", nil)); !reflect.DeepEqual(cold, warm) {
		t.Errorf("the side file and the thread differ: %+v, %+v", cold.Thread.Light, warm.Thread.Light)
	}
}

// A secret set after a thread was saved, or after its views were made, is in no
// answer: not from memory, not from the side file, not in part.
func TestLightThreadHidesASecretSetLater(t *testing.T) {
	const secret = "zq9-late-secret-value-4471"
	dir, secrets := t.TempDir(), t.TempDir()
	s := NewThreadStore(dir)
	td := longThread(30)
	td.Turns[29].Steps[2].Output = "token " + secret
	td.Turns[29].AssistantMD = "It is " + secret
	td.Turns[29].Steps[0].Output = strings.Repeat("x", lightTextMax-8) + secret
	if err := s.SaveThread(persistedThreadRecord{Detail: td}); err != nil {
		t.Fatal(err)
	}
	_ = s.SaveIndex([]ThreadSummary{td.ThreadSummary})
	srv, m, get := lightServer(t, dir, secrets)
	if !strings.Contains(get("?view=light", nil).Body.String(), secret) {
		t.Fatal("the test's thread does not show its text")
	}
	k := threadKey(m, "thr-light")
	srv.runner.storeMu.Lock()
	srv.runner.saveLight(srv.runner.store, k, "thr-light")
	srv.runner.storeMu.Unlock()

	if err := os.WriteFile(filepath.Join(secrets, "LATE"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(secretRefreshMinInterval + 20*time.Millisecond)
	for _, path := range []string{"?view=light", "", "/turns?from=0&to=30", "/turns?from=0&to=30&view=light"} {
		if body := get(path, nil).Body.String(); strings.Contains(body, secret[:12]) {
			t.Errorf("GET thread%s has the secret", path)
		}
	}
	srv2, m2, _ := lightServer(t, dir, secrets)
	raw, ok := srv2.runner.lightFromDisk(srv2.runner.store, m2, "thr-light", ThreadMark{})
	if !ok || strings.Contains(string(raw), secret[:12]) {
		t.Errorf("from the side file: used %v, or it has the secret", ok)
	}
}

// sameTurn must see each field, or a change to one is never sent. A field added
// later fails here until sameTurn and sameStep know it.
func TestSameTurnSeesEachField(t *testing.T) {
	check := func(name string, v reflect.Value, same func() bool) {
		for i := range v.NumField() {
			f := v.Field(i)
			old := reflect.New(f.Type()).Elem()
			old.Set(f)
			switch f.Kind() {
			case reflect.String:
				f.SetString("changed")
			case reflect.Int, reflect.Int64:
				f.SetInt(41)
			case reflect.Bool:
				f.SetBool(true)
			case reflect.Slice:
				f.Set(reflect.MakeSlice(f.Type(), 1, 1))
			case reflect.Pointer:
				f.Set(reflect.New(f.Type().Elem()))
			default:
				t.Fatalf("%s.%s: the test does not know %s", name, v.Type().Field(i).Name, f.Kind())
			}
			if same() {
				t.Errorf("a change to %s.%s is not seen", name, v.Type().Field(i).Name)
			}
			f.Set(old)
		}
		if !same() {
			t.Errorf("%s is not the same as itself", name)
		}
	}
	a, b := Turn{ID: "t"}, Turn{ID: "t"}
	check("Turn", reflect.ValueOf(&b).Elem(), func() bool { return sameTurn(&a, &b) })
	x, y := ToolStep{ID: "s"}, ToolStep{ID: "s"}
	check("ToolStep", reflect.ValueOf(&y).Elem(), func() bool { return sameStep(x, y) })
}

func TestChangedLines(t *testing.T) {
	for _, c := range []struct {
		before, after  string
		added, removed int
	}{
		{"", "a\nb\n", 2, 0},
		{"a\nb\n", "", 0, 2},
		{"a\nb\nc\n", "a\nx\nc\n", 1, 1},
		{"a\nb\nc\nd\n", "b\nc\na\nd\n", 1, 1},
		{"a\r\nb\r\n", "a\nb\n", 0, 0},
	} {
		if a, r := changedLines(c.before, c.after); a != c.added || r != c.removed {
			t.Errorf("changedLines(%q, %q) = +%d -%d, want +%d -%d", c.before, c.after, a, r, c.added, c.removed)
		}
	}
}

func TestLightThreadThatIsNotThere(t *testing.T) {
	srv, m, get := lightServer(t, t.TempDir(), "")
	if w := get("?view=light", nil); w.Code != http.StatusNotFound {
		t.Errorf("answered %d", w.Code)
	}
	if _, err := srv.runner.ThreadTurns(context.Background(), m, "thr-light", 0, 1, false); err == nil {
		t.Error("turns of no thread")
	}
}
