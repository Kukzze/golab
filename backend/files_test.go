package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func goFiles(names ...string) []SourceFile {
	files := make([]SourceFile, 0, len(names))
	for _, name := range names {
		files = append(files, SourceFile{Name: name, Content: "package main"})
	}
	return files
}

func TestRunFilesValidation(t *testing.T) {
	// Without a place for the workspace, a request that is accepted fails right
	// after the validation. So a 400 also says that nothing was written before.
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	t.Setenv("TMP", missing)
	const accepted = "Could not create workspace"

	const (
		eleven  = "a.go b.go c.go d.go e.go f.go g.go h.go i.go j.go k.go"
		badName = "Use letters, digits, _, - and . only, start with a letter or a digit, and end with .go."
		tooBig  = "Files too large. Maximum size is 32 KB for all of them together."
	)
	quotes := strings.Repeat(`"`, maxFilesSize/maxFiles)
	var largest []SourceFile
	for i := range maxFiles {
		largest = append(largest, SourceFile{string(rune('a'+i)) + strings.Repeat("x", 60) + ".go", quotes})
	}
	half := strings.Repeat("x", maxFilesSize/2)

	type body = map[string]any
	type testCase struct {
		name string
		body body
		want string
	}
	cases := []testCase{
		{"two files", body{"files": goFiles("main.go", "util.go")}, accepted},
		{"no main.go", body{"files": goFiles("hello.go")}, accepted},
		{"ten files", body{"files": goFiles(strings.Fields(eleven)[:10]...)}, accepted},
		{"eleven files", body{"files": goFiles(strings.Fields(eleven)...)}, "Too many files. Maximum is 10."},
		{"empty list", body{"files": []SourceFile{}}, "Files cannot be empty"},
		{"no list", body{"files": nil}, "Code cannot be empty"},
		{"not a list", body{"files": "main.go"}, "Invalid request body"},
		{"code and no list", body{"code": "x", "files": nil}, accepted},
		{"code and files", body{"code": "x", "files": goFiles("main.go")}, "Send either code or files, not both"},
		{"code and an empty list", body{"code": "x", "files": []SourceFile{}}, "Send either code or files, not both"},
		{"empty code and files", body{"code": "", "files": goFiles("main.go")}, accepted},
		{"same name", body{"files": goFiles("util.go", "main.go", "util.go")}, `There are two files named "util.go". Upper and lower case count as the same.`},
		{"same name in upper case", body{"files": goFiles("util.go", "Util.go")}, `There are two files named "Util.go". Upper and lower case count as the same.`},
		{"empty file", body{"files": []SourceFile{{"main.go", "package main"}, {"util.go", ""}}}, `File "util.go" cannot be empty`},
		{"blank file", body{"files": []SourceFile{{"main.go", " \t\n"}}}, `File "main.go" cannot be empty`},
		{"32 KB", body{"files": []SourceFile{{"main.go", half}, {"util.go", half}}}, accepted},
		{"32 KB and a byte", body{"files": []SourceFile{{"main.go", half}, {"util.go", half + "x"}}}, tooBig},
		{"32 KB and a byte in one file", body{"files": []SourceFile{{"main.go", half + half + "x"}}}, tooBig},
		{"largest request", body{"files": largest, "input": strings.Repeat("\n", maxInputSize)}, accepted},
		{"oversized input", body{"files": goFiles("main.go"), "input": strings.Repeat("x", maxInputSize+1)}, "Input too large. Maximum size is 10 KB."},
		{"64 characters", body{"files": goFiles(strings.Repeat("x", 61) + ".go")}, accepted},
		{"65 characters", body{"files": goFiles(strings.Repeat("x", 62) + ".go")}, "File name too long. Maximum is 64 characters."},
		{"test file", body{"files": goFiles("main.go", "util_test.go")}, `Invalid file name "util_test.go". Go leaves test files out of a program.`},
	}
	for _, name := range []string{
		"1.go", "a-b_c.d.go", "a..go", "test.go", "MAIN.go",
		// go build only looks at such endings when it picks the files itself.
		"util_windows.go", "robot_arm.go",
	} {
		cases = append(cases, testCase{"name " + name, body{"files": goFiles(name)}, accepted})
	}
	for _, name := range []string{
		"../x.go", "/etc/x.go", "a/b.go", `a\b.go`, `..\x.go`, `C:\x.go`, "C:x.go", "x\x00.go", "..go", "x.go\x00", "x.go/", "x.go\n",
		"", ".go", ".x.go", "_x.go", "-x.go", "x", "x.txt", "x.GO", "x.go.", "go.mod", " x.go", "x y.go", "x$(id).go", "ü.go", strings.Repeat("ü", 60) + ".go",
	} {
		quoted, err := json.Marshal(name)
		if err != nil {
			t.Fatal(err)
		}
		// JSON and %q differ in how they write a NUL.
		shown := strings.ReplaceAll(string(quoted), `\u0000`, `\x00`)
		cases = append(cases, testCase{"name " + shown, body{"files": goFiles("main.go", name)}, "Invalid file name " + shown + ". " + badName})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			status := http.StatusBadRequest
			if tc.want == accepted {
				status = http.StatusInternalServerError
			}
			got := requestJSON(t, runCode, http.MethodPost, "/run", string(request), status)
			if got["error"] != tc.want {
				t.Errorf("got %v, want error %q", got, tc.want)
			}
		})
	}
}

// A docker that keeps what it was asked to compile: the command inside the
// container, and a copy of the workspace.
const compilingDocker = `#!/bin/sh
all="$*"
case "$all" in
*golab-compile-*)
    for arg; do
        case "$arg" in
        type=bind,source=*)
            dir=${arg#type=bind,source=}
            /bin/cp -r "${dir%%,*}" "$SEEN"
            ;;
        esac
    done
    echo "${all#* compiler }" >"$SEEN.command"
    exit "$COMPILE_EXIT"
    ;;
esac
`

func TestRunFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Docker stand-in uses /bin/sh")
	}

	const build = "go build -trimpath -o /workspace/program"
	for _, tc := range []struct {
		name, body, exit, command string
		files                     map[string]string
	}{
		{
			"files", `{"files":[{"name":"z.go","content":"\npackage main\n"},{"name":"main.go","content":"b"},{"name":"a.go","content":"c"}]}`, "0",
			build + " /workspace/z.go /workspace/main.go /workspace/a.go",
			map[string]string{"z.go": "\npackage main\n", "main.go": "b", "a.go": "c"},
		},
		{
			"files that don't compile", `{"files":[{"name":"main.go","content":"a"},{"name":"util.go","content":"b"}]}`, "1",
			build + " /workspace/main.go /workspace/util.go",
			map[string]string{"main.go": "a", "util.go": "b"},
		},
		{
			"code", `{"code":"\npackage main\n"}`, "0",
			build + " /workspace/main.go",
			map[string]string{"main.go": "package main"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, workspaces := t.TempDir(), t.TempDir()
			seen := filepath.Join(bin, "seen")
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(compilingDocker), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("TMPDIR", workspaces)
			t.Setenv("GOLAB_COMPILER_IMAGE", "compiler")
			t.Setenv("SEEN", seen)
			t.Setenv("COMPILE_EXIT", tc.exit)

			got := requestJSON(t, runCode, http.MethodPost, "/run", tc.body, http.StatusOK)
			if want := float64(tc.exit[0] - '0'); got["exitCode"] != want {
				t.Errorf("exitCode = %v, want %v", got["exitCode"], want)
			}

			command, err := os.ReadFile(seen + ".command")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(command)); got != tc.command {
				t.Errorf("compiled with\n%s\nwant\n%s", got, tc.command)
			}
			inside, err := os.ReadDir(seen)
			if err != nil {
				t.Fatal(err)
			}
			files := make(map[string]string)
			for _, entry := range inside {
				content, err := os.ReadFile(filepath.Join(seen, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				files[entry.Name()] = string(content)
			}
			if !maps.Equal(files, tc.files) {
				t.Errorf("the workspace had %q, want %q", files, tc.files)
			}
			if left, err := os.ReadDir(workspaces); err != nil || len(left) != 0 {
				t.Errorf("workspaces left behind: %v, %v", left, err)
			}
		})
	}
}
