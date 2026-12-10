// Structural guard: the brand files and fonts are what their records say.
//
// The console's static files and the Zitadel sign-in assets include files
// copied byte for byte from elsewhere: the FORA brand kit and two fonts from
// google/fonts. Each place keeps a record of them -- the console's ASSETS.md
// and the branding README -- naming every file's source and its git blob id,
// the id `git hash-object` prints, which makes "copied unmodified" checkable
// against the source. This guard holds the records to the files:
//   - every file a record lists has the blob id the record gives it;
//   - every file in a recorded directory is listed, so a new file arrives
//     with its source;
//   - the files both places carry are the same bytes: Instrument Sans with
//     its licence, and the lockup for dark backgrounds.
package guards

import (
	"crypto/sha1"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// brandRecords are the two records and the directories each one covers. A
// record's file names are relative to its base.
var brandRecords = []struct {
	doc, base string
	dirs      []string
}{
	{"src/console/internal/web/ASSETS.md", "src/console/internal/web/static", []string{"brand", "fonts"}},
	{"deploy/zitadel/bootstrap/branding/README.md", "deploy/zitadel/bootstrap/branding", []string{"."}},
}

// sharedBrandFiles are the copies both places carry, console path first.
var sharedBrandFiles = [][2]string{
	{
		"src/console/internal/web/static/fonts/instrument-sans/instrument-sans.ttf",
		"deploy/zitadel/bootstrap/branding/instrument-sans.ttf",
	},
	{"src/console/internal/web/static/fonts/instrument-sans/OFL.txt", "deploy/zitadel/bootstrap/branding/OFL.txt"},
	{
		"src/console/internal/web/static/brand/fora-lockup-small-on-dark.svg",
		"deploy/zitadel/bootstrap/branding/fora-lockup-small-on-dark.svg",
	},
}

// reRecordRow is one table row of a record: the file name in the first cell,
// in backticks, and a 40-digit blob id in backticks later in the row.
var reRecordRow = regexp.MustCompile("(?m)^\\|\\s*`([^`]+)`\\s*\\|.*`([0-9a-f]{40})`")

func TestBrandFilesMatchTheirRecords(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	for _, record := range brandRecords {
		rows := reRecordRow.FindAllStringSubmatch(readText(t, filepath.Join(root, record.doc)), -1)
		if len(rows) == 0 {
			t.Fatalf("%s lists no file with a blob id, so there is nothing to check", record.doc)
		}
		listed := map[string]bool{}
		for _, row := range rows {
			listed[row[1]] = true
			got := gitBlobID(t, filepath.Join(root, record.base, filepath.FromSlash(row[1])))
			if got != row[2] {
				t.Errorf("%s gives %s the blob %s, but the file's is %s", record.doc, row[1], row[2], got)
			}
		}
		for _, dir := range record.dirs {
			for _, name := range recordedDirFiles(t, filepath.Join(root, record.base), dir) {
				if !listed[name] {
					t.Errorf("%s is in %s's directory but the record does not list it with its source",
						name, record.doc)
				}
			}
		}
	}
	for _, pair := range sharedBrandFiles {
		if a, b := gitBlobID(t, filepath.Join(root, pair[0])), gitBlobID(t, filepath.Join(root, pair[1])); a != b {
			t.Errorf("%s and %s are copies of one file and differ (%s, %s)", pair[0], pair[1], a, b)
		}
	}
}

// recordedDirFiles is every file under base/dir, as a slash path relative to
// base. "." is base's own files alone: the branding directory holds no
// subdirectory. Hidden files and the record itself are not copies of
// anything, so they are left out.
func recordedDirFiles(t *testing.T, base, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(filepath.Join(base, dir), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if dir == "." && path != base {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || d.Name() == "README.md" {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		names = append(names, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// gitBlobID is the id git gives a file's bytes: the SHA-1 of "blob", the
// length and a NUL, then the bytes. SHA-1 here names a blob the way git does;
// it protects nothing.
func gitBlobID(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	h := sha1.New()
	h.Write([]byte("blob " + strconv.Itoa(len(raw)) + "\x00"))
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
