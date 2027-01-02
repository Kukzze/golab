package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	maxFiles          = 10
	maxFilesSize      = 32 * 1024 // 32 KB, all files together
	maxFileNameLength = 64
)

// SourceFile is one Go file of a program.
type SourceFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// A file in the workspace itself, not in a folder. go build would leave out a
// name that starts with "." or "_", and refuse one that starts with "-".
var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*\.go$`)

// sourceFiles returns the files to compile, or an error with a text for the
// client. It looks at all of them, so call it before writing the first one.
func sourceFiles(req RunRequest) ([]SourceFile, error) {
	if req.Files == nil {
		code := strings.TrimSpace(req.Code)

		if code == "" {
			return nil, errors.New("Code cannot be empty")
		}

		if len(code) > maxCodeSize {
			return nil, errors.New("Code too large. Maximum size is 10 KB.")
		}

		return []SourceFile{{Name: "main.go", Content: code}}, nil
	}

	if req.Code != "" {
		return nil, errors.New("Send either code or files, not both")
	}

	if len(req.Files) == 0 {
		return nil, errors.New("Files cannot be empty")
	}

	if len(req.Files) > maxFiles {
		return nil, fmt.Errorf("Too many files. Maximum is %d.", maxFiles)
	}

	seen := make(map[string]bool)

	for _, file := range req.Files {
		if err := checkFileName(file.Name); err != nil {
			return nil, err
		}

		// Two such names are one file on the disks of Windows and macOS.
		name := strings.ToLower(file.Name)

		if seen[name] {
			return nil, fmt.Errorf("There are two files named %q. Upper and lower case count as the same.", file.Name)
		}

		seen[name] = true

		if strings.TrimSpace(file.Content) == "" {
			return nil, fmt.Errorf("File %q cannot be empty", file.Name)
		}
	}

	if codeSize(req.Files) > maxFilesSize {
		return nil, errors.New("Files too large. Maximum size is 32 KB for all of them together.")
	}

	return req.Files, nil
}

func checkFileName(name string) error {
	if utf8.RuneCountInString(name) > maxFileNameLength {
		return fmt.Errorf("File name too long. Maximum is %d characters.", maxFileNameLength)
	}

	if !fileName.MatchString(name) {
		return fmt.Errorf("Invalid file name %q. Use letters, digits, _, - and . only, start with a letter or a digit, and end with .go.", name)
	}

	if strings.HasSuffix(name, "_test.go") {
		return fmt.Errorf("Invalid file name %q. Go leaves test files out of a program.", name)
	}

	return nil
}

func codeSize(files []SourceFile) int {
	size := 0

	for _, file := range files {
		size += len(file.Content)
	}

	return size
}
