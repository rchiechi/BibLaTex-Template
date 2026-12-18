package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// findDeps runs pdflatex with -record flag to find all dependencies
func findDeps(texFile string) ([]string, error) {
	cmd := exec.Command("pdflatex", "-draft", "-record", "-halt-on-error", "-interaction=nonstopmode", texFile)
	output, err := cmd.CombinedOutput()
	
	if err != nil {
		// Provide more context about what went wrong
		if strings.Contains(err.Error(), "executable file not found") {
			return nil, fmt.Errorf("pdflatex not found in PATH")
		}
		// If pdflatex ran but failed, include some output for debugging
		outputStr := string(output)
		if len(outputStr) > 1000 {
			// Show last 1000 chars which usually contain the error
			outputStr = "..." + outputStr[len(outputStr)-1000:]
		}
		return nil, fmt.Errorf("pdflatex failed for %s: %v\nOutput: %s", texFile, err, outputStr)
	}
	
	// Read the .fls file
	flsFile := strings.TrimSuffix(texFile, ".tex") + ".fls"
	content, err := ioutil.ReadFile(flsFile)
	if err != nil {
		return nil, fmt.Errorf("error reading .fls file: %v", err)
	}
	
	// Parse dependencies
	deps := []string{}
	seenDeps := make(map[string]bool)
	
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		// Skip absolute paths, OUTPUT lines, and PWD lines
		if strings.HasPrefix(line, "INPUT /") ||
			strings.HasPrefix(line, "OUTPUT ") ||
			strings.HasPrefix(line, "PWD ") {
			continue
		}
		
		if strings.HasPrefix(line, "INPUT ") {
			dep := strings.TrimPrefix(line, "INPUT ")
			if !seenDeps[dep] {
				deps = append(deps, dep)
				seenDeps[dep] = true
			}
		}
	}
	
	return deps, nil
}

// checkTex verifies that a tex file compiles without errors
func checkTex(texFile string) error {
	cmd := exec.Command("pdflatex", "-draft", "-halt-on-error", "-interaction=nonstopmode", texFile)
	output, err := cmd.CombinedOutput()
	
	if err != nil {
		return fmt.Errorf("LaTeX compilation failed for %s:\n%s", texFile, string(output))
	}
	
	return nil
}

// findBadChars searches the log file for Unicode characters that break pdflatex
func findBadChars(logFile string) ([]string, error) {
	content, err := ioutil.ReadFile(logFile)
	if err != nil {
		return nil, err
	}
	
	// Look for "There is no X (U+XXXX) in font" patterns
	re := regexp.MustCompile(`There is no (.) \(.*?\) in font`)
	matches := re.FindAllStringSubmatch(string(content), -1)
	
	badChars := []string{}
	seen := make(map[string]bool)
	
	for _, match := range matches {
		if len(match) > 1 && !seen[match[1]] {
			badChars = append(badChars, match[1])
			seen[match[1]] = true
		}
	}
	
	return badChars, nil
}

// findBadCharLocations searches for bad characters in tex/bib files (not bbl).
// Comments in .tex files and non-printing .bib fields (abstract etc.) are
// ignored; the number of such skipped .bib fields is returned as skipped.
func findBadCharLocations(badChar string, dir string) (locations []string, skipped int, err error) {
	patterns := []string{"*.tex", "*.bib"}
	for _, pattern := range patterns {
		files, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			continue
		}

		for _, file := range files {
			content, err := ioutil.ReadFile(file)
			if err != nil || !strings.Contains(string(content), badChar) {
				continue
			}
			isTex := strings.HasSuffix(file, ".tex")
			field := "" // current .bib field, tracked across continuation lines
			for i, line := range strings.Split(string(content), "\n") {
				searchable := line
				if isTex {
					// pdflatex never sees comments (and latexpand strips them),
					// so a bad character in a comment is harmless.
					searchable = stripTeXComment(line)
				} else if bibEntryRe.MatchString(line) {
					field = ""
				} else if m := bibFieldRe.FindStringSubmatch(line); m != nil {
					field = strings.ToLower(m[1])
				}
				idx := strings.Index(searchable, badChar)
				if idx < 0 {
					continue
				}
				if !isTex && nonPrintingFields[field] {
					skipped++
					continue
				}
				label := ""
				if field != "" {
					label = "[" + field + "] "
				}
				locations = append(locations, fmt.Sprintf("%s:%d: %s%s",
					file, i+1, label, snippet(line, idx, idx+len(badChar))))
			}
		}
	}
	return locations, skipped, nil
}

// nonPrintingFields are .bib/.bbl fields that standard biblatex styles never
// typeset, so bad characters in them cannot cause pdflatex font errors.
var nonPrintingFields = map[string]bool{
	"abstract":   true,
	"annotation": true,
	"annote":     true,
	"file":       true,
	"keywords":   true,
	"review":     true,
}

// snippet returns a short excerpt of line around [start, end) so that long
// .bib fields (abstracts, titles) don't flood the terminal.
func snippet(line string, start, end int) string {
	const before, after = 30, 40
	from, to := start-before, end+after
	if from < 0 {
		from = 0
	}
	if to > len(line) {
		to = len(line)
	}
	// Break at a word boundary if there's one nearby, else at a rune boundary.
	if from > 0 {
		if sp := strings.IndexByte(line[from:start], ' '); sp >= 0 && sp < 15 {
			from += sp + 1
		}
	}
	if to < len(line) {
		if sp := strings.LastIndexByte(line[end:to], ' '); sp >= 0 && to-(end+sp) < 15 {
			to = end + sp
		}
	}
	for from > 0 && !utf8.RuneStart(line[from]) {
		from--
	}
	for to < len(line) && !utf8.RuneStart(line[to]) {
		to++
	}
	s := strings.TrimSpace(line[from:to])
	if from > 0 {
		s = "…" + s
	}
	if to < len(line) {
		s += "…"
	}
	return s
}

// stripTeXComment returns line with any trailing TeX comment removed.
// A % starts a comment unless it is escaped (\%); in \\% the backslash is
// escaped and the % does start a comment. Scanning bytes is UTF-8 safe because
// '\\' and '%' never occur inside multi-byte sequences.
func stripTeXComment(line string) string {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++ // skip the escaped character
		case '%':
			return line[:i]
		}
	}
	return line
}

// texMacrosFor lists LaTeX commands that biber decodes into the given Unicode
// character when it writes the .bbl, so a .bib containing e.g. {\textemdash}
// produces a literal — in the .bbl even though the .bib itself is pure ASCII.
var texMacrosFor = map[string][]string{
	"—": {`\textemdash`, `\emdash`},
	"–": {`\textendash`, `\endash`},
	"†": {`\textdagger`, `\dagger`, `\dag`},
	"‡": {`\textdaggerdbl`, `\ddagger`, `\ddag`},
	"‘": {`\textquoteleft`},
	"’": {`\textquoteright`},
	"“": {`\textquotedblleft`},
	"”": {`\textquotedblright`},
	"…": {`\textellipsis`, `\dots`, `\ldots`},
}

// charIndex returns the span of badChar in a .bib line, matched either
// literally or as one of the LaTeX commands biber turns into it; -1 if absent.
func charIndex(line, badChar string) (int, int) {
	if i := strings.Index(line, badChar); i >= 0 {
		return i, i + len(badChar)
	}
	for _, macro := range texMacrosFor[badChar] {
		// Require a non-letter after the macro so \dag doesn't match \dagger etc.
		re := regexp.MustCompile(regexp.QuoteMeta(macro) + `(?:[^A-Za-z]|$)`)
		if loc := re.FindStringIndex(line); loc != nil {
			return loc[0], loc[0] + len(macro)
		}
	}
	return -1, -1
}

var (
	bblEntryRe   = regexp.MustCompile(`^\s*\\entry\{([^}]*)\}`)                    // biblatex/biber
	bblBibitemRe = regexp.MustCompile(`^\s*\\bibitem(?:\[[^\]]*\])?\{([^}]*)\}`)   // bibtex
	bblFieldRe   = regexp.MustCompile(`^\s*\\(?:field|name|list|verb|range)\{([^}]*)\}`)
	bibFieldRe   = regexp.MustCompile(`^\s*([A-Za-z][\w-]*)\s*=`)
	bibEntryRe   = regexp.MustCompile(`^\s*@`)
)

// bblHit is one occurrence of a bad character in the .bbl.
type bblHit struct {
	key   string // citation key of the enclosing entry
	field string // biblatex field (e.g. "title"); empty for bibtex .bbl files
}

// findCharInBbl returns the entries/fields in bblFile that contain badChar.
func findCharInBbl(badChar, bblFile string) ([]bblHit, error) {
	content, err := ioutil.ReadFile(bblFile)
	if err != nil {
		return nil, err
	}
	hits := []bblHit{}
	seen := make(map[bblHit]bool)
	key, field := "", ""
	for _, line := range strings.Split(string(content), "\n") {
		if m := bblEntryRe.FindStringSubmatch(line); m != nil {
			key, field = m[1], ""
		} else if m := bblBibitemRe.FindStringSubmatch(line); m != nil {
			key, field = m[1], ""
		} else if m := bblFieldRe.FindStringSubmatch(line); m != nil {
			field = m[1]
		}
		if key == "" || !strings.Contains(line, badChar) {
			continue
		}
		h := bblHit{key: key, field: field}
		if !seen[h] {
			seen[h] = true
			hits = append(hits, h)
		}
	}
	return hits, nil
}

// traceBadCharToBib finds where badChar in bblFile comes from in the .bib
// files in dir, returning "file:line: [key.field] excerpt" locations. Hits in
// fields that are never typeset (abstract etc.) are only counted in skipped.
func traceBadCharToBib(badChar, bblFile, dir string) (locations []string, skipped int, err error) {
	hits, err := findCharInBbl(badChar, bblFile)
	if err != nil || len(hits) == 0 {
		return nil, 0, err
	}
	bibFiles, _ := filepath.Glob(filepath.Join(dir, "*.bib"))

	reported := make(map[string]bool) // bib file:line already listed
	for _, h := range hits {
		if nonPrintingFields[strings.ToLower(h.field)] {
			skipped++
			continue
		}
		label := h.key
		if h.field != "" {
			label += "." + h.field
		}
		found := false
		for _, bib := range bibFiles {
			content, err := ioutil.ReadFile(bib)
			if err != nil {
				continue
			}
			lines := strings.Split(string(content), "\n")
			start, end, ok := findBibEntry(lines, h.key)
			if !ok {
				continue
			}
			found = true

			// Narrow to the field if we can find it; biber sometimes renames
			// fields (journal -> journaltitle), so fall back to the whole entry.
			from, to := start, end
			if fs, fe, ok := findBibField(lines, start, end, h.field); ok {
				from, to = fs, fe
			}
			matched := false
			field := ""
			for i := from; i < to; i++ {
				if m := bibFieldRe.FindStringSubmatch(lines[i]); m != nil {
					field = strings.ToLower(m[1])
				}
				if nonPrintingFields[field] {
					continue // whole-entry fallback must not land in the abstract
				}
				s, e := charIndex(lines[i], badChar)
				if s < 0 {
					continue
				}
				matched = true
				lineID := fmt.Sprintf("%s:%d", bib, i)
				if !reported[lineID] {
					reported[lineID] = true
					locations = append(locations, fmt.Sprintf("%s:%d: [%s] %s", bib, i+1, label, snippet(lines[i], s, e)))
				}
			}
			if !matched {
				locations = append(locations, fmt.Sprintf("%s:%d: [%s] check this entry (could not pinpoint the line)",
					bib, from+1, label))
			}
		}
		if !found {
			locations = append(locations, fmt.Sprintf("%s: [%s] entry not found in any .bib in %s", bblFile, label, dir))
		}
	}
	return locations, skipped, nil
}

// findBibEntry returns the line range [start, end) of the entry with the given key.
func findBibEntry(lines []string, key string) (int, int, bool) {
	re := regexp.MustCompile(`^\s*@\w+\s*[{(]\s*` + regexp.QuoteMeta(key) + `\s*,`)
	for i, line := range lines {
		if !re.MatchString(line) {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if bibEntryRe.MatchString(lines[j]) {
				end = j
				break
			}
		}
		return i, end, true
	}
	return 0, 0, false
}

// bblFieldAliases maps biblatex field names written to the .bbl back to the
// legacy BibTeX names biber accepts as input.
var bblFieldAliases = map[string]string{
	"journaltitle": "journal",
	"location":     "address",
	"institution":  "school",
	"annotation":   "annote",
	"eprinttype":   "archiveprefix",
	"eprintclass":  "primaryclass",
	"sortkey":      "key",
}

// findBibField returns the line range [start, end) of field within an entry.
func findBibField(lines []string, entryStart, entryEnd int, field string) (int, int, bool) {
	if field == "" {
		return 0, 0, false
	}
	alias := bblFieldAliases[strings.ToLower(field)]
	for i := entryStart + 1; i < entryEnd; i++ {
		m := bibFieldRe.FindStringSubmatch(lines[i])
		if m == nil || !(strings.EqualFold(m[1], field) || (alias != "" && strings.EqualFold(m[1], alias))) {
			continue
		}
		end := entryEnd
		for j := i + 1; j < entryEnd; j++ {
			if bibFieldRe.MatchString(lines[j]) {
				end = j
				break
			}
		}
		return i, end, true
	}
	return 0, 0, false
}

// runLatexpand flattens the tex file using latexpand
func runLatexpand(texFile string, bblFile string) error {
	// Create temporary file
	tmpFile := texFile + "_tmp.tex"
	if err := os.Rename(texFile, tmpFile); err != nil {
		return fmt.Errorf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmpFile)
	
	// Build latexpand command
	args := []string{"--verbose", "--fatal", "--expand-usepackage"}
	
	// Check if bbl file exists
	if bblFile != "" {
		if _, err := os.Stat(bblFile); err == nil {
			args = append(args, "--expand-bbl", bblFile)
		}
	}
	
	args = append(args, "-o", texFile, tmpFile)
	
	cmd := exec.Command("latexpand", args...)
	output, err := cmd.CombinedOutput()
	
	if err != nil {
		// Try to restore original file
		os.Rename(tmpFile, texFile)
		
		// Check for specific error types
		if strings.Contains(err.Error(), "executable file not found") {
			return fmt.Errorf("latexpand not found in PATH - it should be included with TeX Live")
		}
		
		return fmt.Errorf("latexpand failed to process %s: %v\nOutput: %s", texFile, err, string(output))
	}
	
	return nil
}

// extractBibliography finds bibliography references in tex file
func extractBibliography(texFile string) (string, error) {
	content, err := ioutil.ReadFile(texFile)
	if err != nil {
		return "", err
	}
	
	// Look for \bibliography{...} command
	re := regexp.MustCompile(`\\bibliography\{([^}]+)\}`)
	matches := re.FindStringSubmatch(string(content))
	
	if len(matches) > 1 {
		return matches[1] + ".bib", nil
	}
	
	return "", nil
}