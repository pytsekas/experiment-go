package xmlfmt_test

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

// parseFileWith runs whichever parser reg holds for a testdata file's root
// element. Both format test files share it so that adding a format adds a
// registrar, not another copy of this plumbing.
func parseFileWith(t *testing.T, name string, reg *consumption.Registry) ([]consumption.Reading, []int, error) {
	t.Helper()

	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()

	return parseReaderWith(t, f, reg)
}

// parseStringWith is parseFileWith for a document shape not worth committing
// as a fixture.
func parseStringWith(t *testing.T, doc string, reg *consumption.Registry) ([]consumption.Reading, []int, error) {
	t.Helper()

	return parseReaderWith(t, strings.NewReader(doc), reg)
}

func parseReaderWith(t *testing.T, r io.Reader, reg *consumption.Registry) ([]consumption.Reading, []int, error) {
	t.Helper()

	d := xml.NewDecoder(r)
	p, root, err := reg.For(d)
	if err != nil {
		return nil, nil, err
	}

	var (
		all   []consumption.Reading
		sizes []int
	)
	err = p.Parse(context.Background(), d, root, func(batch []consumption.Reading) error {
		sizes = append(sizes, len(batch))
		all = append(all, batch...)

		return nil
	})

	return all, sizes, err
}
