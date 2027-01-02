package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A docker that writes down how it was called. The first `run` for a container
// of the phase in HANG doesn't finish on its own, and `rm` finds nothing the
// first LATE times.
const hangingDocker = `#!/bin/sh
echo "$*" >>"$CALLS"
case "$1 $*" in
"run "*golab-$HANG-*)
    if [ ! -e "$CALLS.hung" ]; then
        : >"$CALLS.hung"
        exec /bin/sleep 60
    fi
    ;;
"rm "*)
    n=0
    [ -e "$CALLS.late" ] && read -r n <"$CALLS.late"
    echo $((n + 1)) >"$CALLS.late"
    [ "$n" -ge "$LATE" ] && echo "$3"
    ;;
esac
exit 0
`

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("still no %s after 10 seconds", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCancelledRunIsCleanedUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Docker stand-in uses /bin/sh")
	}

	for _, tc := range []struct {
		name, phase string
		late        int
	}{
		{"while compiling", "compile", 0},
		{"while running", "run", 0},
		{"while docker is still creating the container", "run", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, workspaces := t.TempDir(), t.TempDir()
			calls := filepath.Join(bin, "calls")
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(hangingDocker), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("TMPDIR", workspaces)
			t.Setenv("CALLS", calls)
			t.Setenv("HANG", tc.phase)
			t.Setenv("LATE", strconv.Itoa(tc.late))
			called := func() string {
				text, _ := os.ReadFile(calls)
				return string(text)
			}

			server := httptest.NewServer(http.HandlerFunc(runCode))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			send := func(ctx context.Context) (*http.Response, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/run", strings.NewReader(`{"code":"x"}`))
				if err != nil {
					return nil, err
				}
				return http.DefaultClient.Do(req)
			}

			answer := make(chan error, 1)
			go func() {
				_, err := send(ctx)
				answer <- err
			}()
			waitFor(t, "container that hangs", func() bool {
				_, err := os.Stat(calls + ".hung")
				return err == nil
			})
			cancel()
			if err := <-answer; !errors.Is(err, context.Canceled) {
				t.Fatalf("the client got %v", err)
			}

			waitFor(t, "free runner", func() bool {
				if !runLock.TryLock() {
					return false
				}
				runLock.Unlock()
				return true
			})
			if left, err := os.ReadDir(workspaces); err != nil || len(left) != 0 {
				t.Errorf("workspaces left behind: %v, %v", left, err)
			}
			names := regexp.MustCompile(`--name (golab-` + tc.phase + `-\S+)`).FindStringSubmatch(called())
			if names == nil {
				t.Fatalf("no container of its own:\n%s", called())
			}
			removed := 0
			for _, call := range strings.Split(strings.TrimSpace(called()), "\n") {
				switch {
				case call == "rm -f "+names[1]:
					removed++
				case strings.HasPrefix(call, "rm "):
					t.Errorf("removed something else: docker %s", call)
				case tc.phase == "compile" && strings.Contains(call, "golab-run-"):
					t.Error("the program was started after the cancel")
				}
			}
			if removed != tc.late+1 {
				t.Errorf("docker rm -f %s was called %d times, want %d", names[1], removed, tc.late+1)
			}

			res, err := send(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Errorf("the next run got status %d", res.StatusCode)
			}
		})
	}
}
