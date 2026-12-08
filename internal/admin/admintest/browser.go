package admintest

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// browserTestsEnv, set to 1, turns on the tests that drive the admin in a
// browser. They are skipped without it, as the database tests are without
// DATABASE_URL: a browser is not something every machine that runs go test
// has, and these tests would start one unasked. CHROME_BIN is not the switch,
// because others set it for their own use: GitHub's Ubuntu runners do, and so
// does JavaScript tooling on a developer's machine.
const browserTestsEnv = "VP_BROWSER_TESTS"

// chromeBin is the Chrome or Chromium the browser tests start: CHROME_BIN when
// it is set, or else the first of the usual names on the PATH, or Chrome where
// it installs itself on a Mac.
func chromeBin() (string, error) {
	if bin := os.Getenv("CHROME_BIN"); bin != "" {
		return bin, nil
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if bin, err := exec.LookPath(name); err == nil {
			return bin, nil
		}
	}
	return "", fmt.Errorf("%s=1 asks for the browser tests, but no Chrome or Chromium was found: set CHROME_BIN to one", browserTestsEnv)
}

// browser is a headless Chrome with one page, driven over the pipe Chrome
// gives its DevTools protocol on (--remote-debugging-pipe): JSON messages
// that each end in a zero byte, commands on the browser's descriptor 3 and
// answers and events on 4. Nothing but the standard library is needed for it.
type Browser struct {
	// t is the test that fails when the browser or the page does not do as it
	// is asked: the one that opened it, or a subtest of that one (see in).
	T *testing.T
	*chromePipe
}

type chromePipe struct {
	to      *os.File
	session string

	mu      sync.Mutex
	next    int
	waiting map[int]chan cdpAnswer
	closed  chan struct{}
}

// in is the same browser and page for a subtest, which is then the test that
// fails.
func (b *Browser) In(t *testing.T) *Browser { return &Browser{T: t, chromePipe: b.chromePipe} }

type cdpAnswer struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// OpenBrowser starts Chrome on a profile of its own and opens a blank page.
// The test is skipped unless VP_BROWSER_TESTS is 1, before any browser is
// looked for. No request for a map tile leaves the machine: the tile host's
// name is pointed at a port nothing listens on, so the maps under test are
// drawn without their pictures.
func OpenBrowser(t *testing.T) *Browser {
	t.Helper()
	if os.Getenv(browserTestsEnv) != "1" {
		t.Skipf("%s is not 1: skipping the test that needs a browser", browserTestsEnv)
	}
	bin, err := chromeBin()
	require.NoError(t, err)
	toChrome, to, err := os.Pipe()
	require.NoError(t, err)
	from, fromChrome, err := os.Pipe()
	require.NoError(t, err)
	// Not t.TempDir: Chrome's helpers go on writing to the profile for a
	// moment after the browser is gone, and that cleanup fails the test on a
	// folder it finds not yet empty.
	profile, err := os.MkdirTemp("", "admin-browser-test-")
	require.NoError(t, err)

	args := []string{
		"--headless=new", "--remote-debugging-pipe", "--user-data-dir=" + profile,
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking",
		"--window-size=1280,800",
		"--host-resolver-rules=MAP tile.openstreetmap.org 127.0.0.1:9",
	}
	if runtime.GOOS == "linux" {
		// A hosted Linux runner does not let an unprivileged process make the
		// namespaces Chrome's sandbox wants, and the page under test is ours.
		args = append(args, "--no-sandbox")
	}
	cmd := exec.Command(bin, append(args, "about:blank")...)
	cmd.ExtraFiles = []*os.File{toChrome, fromChrome}
	require.NoError(t, cmd.Start(), "starting %s", bin)
	// The browser holds its ends of the pipes now.
	toChrome.Close()
	fromChrome.Close()

	b := &Browser{T: t, chromePipe: &chromePipe{to: to, waiting: make(map[int]chan cdpAnswer), closed: make(chan struct{})}}
	go b.read(from)
	t.Cleanup(func() {
		// Asked to close, the browser ends its helpers itself. It is killed
		// only if it does not.
		exited := make(chan struct{})
		go func() { cmd.Wait(); close(exited) }()
		to.Write([]byte(`{"id":1000000,"method":"Browser.close"}` + "\x00"))
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-exited
		}
		to.Close()
		from.Close()
		for range 40 {
			if os.RemoveAll(profile) == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("could not remove the browser's profile at %s", profile)
	})

	var target struct {
		TargetID string `json:"targetId"`
	}
	b.Call("Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	b.Call("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	b.session = attached.SessionID
	b.Call("Page.enable", nil, nil)
	return b
}

// read hands each answer to the call that waits for it. Events are dropped:
// the tests ask the page how things stand instead of listening to it.
func (b *chromePipe) read(from *os.File) {
	defer close(b.closed)
	r := bufio.NewReaderSize(from, 1<<20)
	for {
		raw, err := r.ReadBytes(0)
		if err != nil {
			return
		}
		var msg struct {
			ID int `json:"id"`
			cdpAnswer
		}
		if json.Unmarshal(raw[:len(raw)-1], &msg) != nil || msg.ID == 0 {
			continue
		}
		b.mu.Lock()
		ch := b.waiting[msg.ID]
		delete(b.waiting, msg.ID)
		b.mu.Unlock()
		if ch != nil {
			ch <- msg.cdpAnswer
		}
	}
}

// call sends one protocol command and decodes its result into out, which may
// be nil. A command the browser refuses, or does not answer, fails the test.
func (b *Browser) Call(method string, params, out any) {
	b.T.Helper()
	b.mu.Lock()
	b.next++
	id := b.next
	ch := make(chan cdpAnswer, 1)
	b.waiting[id] = ch
	b.mu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if b.session != "" {
		msg["sessionId"] = b.session
	}
	raw, err := json.Marshal(msg)
	require.NoError(b.T, err)
	_, err = b.to.Write(append(raw, 0))
	require.NoError(b.T, err, "sending %s to the browser", method)

	select {
	case answer := <-ch:
		if answer.Error != nil {
			require.FailNow(b.T, fmt.Sprintf("%s: %s", method, answer.Error.Message))
		}
		if out != nil {
			require.NoError(b.T, json.Unmarshal(answer.Result, out), "%s answered %s", method, answer.Result)
		}
	case <-b.closed:
		require.FailNow(b.T, "the browser went away before it answered "+method)
	case <-time.After(30 * time.Second):
		require.FailNow(b.T, "the browser did not answer "+method)
	}
}

// eval runs an expression in the page and decodes its value into out, which
// may be nil. A promise is waited for. An exception fails the test.
func (b *Browser) Eval(expression string, out any) {
	b.T.Helper()
	var got struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	b.Call("Runtime.evaluate", map[string]any{"expression": expression, "awaitPromise": true, "returnByValue": true}, &got)
	if got.ExceptionDetails != nil {
		require.FailNow(b.T, "the page threw: "+got.ExceptionDetails.Text+" "+got.ExceptionDetails.Exception.Description, expression)
	}
	if out != nil {
		require.NoError(b.T, json.Unmarshal(got.Result.Value, out), "%s gave %s", expression, got.Result.Value)
	}
}

// open signs the browser in as an admin of the site and goes to one of its
// pages. beforeScripts runs in the page before any of its own scripts.
func (b *Browser) Open(site *httptest.Server, path, beforeScripts string) {
	b.T.Helper()
	session := CookieFor(b.T, "admin")
	b.Call("Network.setCookie", map[string]any{"name": session.Name, "value": session.Value, "url": site.URL}, nil)
	if beforeScripts != "" {
		b.Call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": beforeScripts}, nil)
	}
	b.Call("Page.navigate", map[string]any{"url": site.URL + path}, nil)
	b.Until("the page has loaded", `document.readyState === "complete" && location.pathname + location.search === `+JSString(path))
}

// pdfMediaBox is a page's size in a PDF, in points: /MediaBox [0 0 w h].
var pdfMediaBox = regexp.MustCompile(`/MediaBox \[0 0 ([0-9.]+) ([0-9.]+)\]`)

// PrintedPages prints the page to PDF as a printer with paper width by height
// inches would, unless the page asks for a size of its own, and gives each
// printed page's size in whole millimetres, such as "210x297" for A4.
func (b *Browser) PrintedPages(width, height float64) []string {
	b.T.Helper()
	var out struct {
		Data string `json:"data"`
	}
	b.Call("Page.printToPDF", map[string]any{"paperWidth": width, "paperHeight": height, "preferCSSPageSize": true}, &out)
	pdf, err := base64.StdEncoding.DecodeString(out.Data)
	require.NoError(b.T, err)
	pages := make([]string, 0)
	for _, m := range pdfMediaBox.FindAllSubmatch(pdf, -1) {
		w, err := strconv.ParseFloat(string(m[1]), 64)
		require.NoError(b.T, err)
		h, err := strconv.ParseFloat(string(m[2]), 64)
		require.NoError(b.T, err)
		pages = append(pages, fmt.Sprintf("%.0fx%.0f", w*25.4/72, h*25.4/72))
	}
	return pages
}

// until waits for a condition in the page to hold, asking again every few
// frames, and fails the test with what it was waiting for when it never does.
func (b *Browser) Until(what, condition string) {
	b.T.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var ok bool
		b.Eval("!!("+condition+")", &ok)
		if ok {
			return
		}
		if time.Now().After(deadline) {
			require.FailNow(b.T, "never happened in the page: "+what, condition)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func JSString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
