package xmlfmt

import (
	"context"
	"encoding/xml"
	"fmt"
	"math"
	"time"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

// seriesFunc consumes one TimeSeries element whose start tag has just been
// read, appending readings and flushing whenever the batch fills.
type seriesFunc func(d *xml.Decoder, batch *[]consumption.Reading, total *int, flush func() error) error

// streamDocument walks the direct children of an already-consumed root
// element, hands each TimeSeries to series and skips everything else, then
// flushes what is left when the root closes.
//
// Skipping every non-series child is what keeps the walk at one level. An
// earlier version fell through to the next token instead, which descended
// into the whole tree: a TimeSeries nested anywhere could inject readings,
// and an element merely sharing the root's local name ended the walk early —
// a half-parsed document reported as stored, which is worse than an error
// because nothing records the loss.
//
// Because Skip and series both consume balanced subtrees, the only end
// element that reaches this loop is the root's own; comparing full names is
// an assertion of that invariant rather than a live check.
func streamDocument(
	ctx context.Context,
	d *xml.Decoder,
	root xml.StartElement,
	batchRows int,
	emit func([]consumption.Reading) error,
	series seriesFunc,
) error {
	batch := make([]consumption.Reading, 0, batchRows)
	total := 0

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := emit(batch); err != nil {
			return err
		}
		batch = batch[:0]

		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			// A cancelled context is an ordinary Cloud Run SIGTERM during
			// scale-down or a caller deadline, not a bad document, so it
			// must be retried rather than quarantined.
			return fmt.Errorf("%w: parse cancelled: %w", consumption.ErrTransient, err)
		}

		tok, err := d.Token()
		if err != nil {
			// io.EOF without a closing root element is a truncated document.
			return fmt.Errorf("%w: reading document: %w", consumption.ErrMalformed, err)
		}

		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name == root.Name {
				return flush()
			}
		case xml.StartElement:
			if t.Name.Local != "TimeSeries" || t.Name.Space != root.Name.Space {
				if err := d.Skip(); err != nil {
					return fmt.Errorf("%w: skipping document child %s: %w", consumption.ErrMalformed, t.Name.Local, err)
				}

				continue
			}

			if err := series(d, &batch, &total, flush); err != nil {
				return err
			}
		}
	}
}

// defaultBatchRows is used when a parser constructor is given a non-positive
// size.
const defaultBatchRows = 5000

// maxReadingsPerDocument stops a crafted document from driving unbounded
// work. It is a backstop behind the transport's body limit, not a substitute
// for it: the two guard different things, and the body limit is free to move.
const maxReadingsPerDocument = 5_000_000

// maxPointPosition bounds a Point's position. ENTSO-E positions index the
// intervals of one period, so even a year of minute data stays far below
// this; the limit exists so that position-1 multiplied by a resolution
// cannot overflow the int64 nanoseconds of a time.Duration.
const maxPointPosition = 1 << 20

// timeIntervalStart mirrors a Period's timeInterval across formats. Only
// Start is used: the end is implied by the resolution and point count.
type timeIntervalStart struct {
	Start string `xml:"start"`
}

// intervalStart is the instant a Point covers: the period start advanced by
// position-1 resolutions.
//
// The position is bounded before the multiply because time.Duration is int64
// nanoseconds, so a large position silently wraps to a plausible-looking
// timestamp — one that Reading.Validate cannot reject, because it is neither
// zero nor malformed, and that would land rows in a partition decades away.
func intervalStart(periodStart time.Time, position int, resolution time.Duration) (time.Time, error) {
	switch {
	case position < 1:
		return time.Time{}, fmt.Errorf("%w: point position %d must be positive", consumption.ErrMalformed, position)
	case position > maxPointPosition:
		return time.Time{}, fmt.Errorf("%w: point position %d exceeds %d", consumption.ErrMalformed, position, maxPointPosition)
	case resolution <= 0:
		return time.Time{}, fmt.Errorf("%w: resolution %s must be positive", consumption.ErrMalformed, resolution)
	}

	return periodStart.Add(time.Duration(position-1) * resolution), nil
}

// requirePointContext checks that a Period's first Point has everything it
// needs already parsed. Absence here means either a required field was
// missing altogether, or it arrived after the Point that needed it — the
// fixed element order these formats share makes those indistinguishable,
// and both are malformed documents rather than something to guess at.
func requirePointContext(meter, unit string, haveStart, haveRes bool) error {
	switch {
	case meter == "":
		return fmt.Errorf("%w: first Point in Period has no metering point id", consumption.ErrMalformed)
	case unit == "":
		return fmt.Errorf("%w: first Point in Period has no unit", consumption.ErrMalformed)
	case !haveStart:
		return fmt.Errorf("%w: first Point in Period has no period start", consumption.ErrMalformed)
	case !haveRes:
		return fmt.Errorf("%w: first Point in Period has no resolution", consumption.ErrMalformed)
	}

	return nil
}

// normaliseInstant turns the minute-precision instants these ENTSO-E formats
// use ("2026-01-01T00:00Z") into something time.RFC3339 accepts.
func normaliseInstant(s string) string {
	if len(s) == len("2006-01-02T15:04Z") && s[len(s)-1] == 'Z' {
		return s[:len(s)-1] + ":00Z"
	}

	return s
}

// parseResolution maps the resolutions these formats allow. A closed set is
// both faster and stricter than a general ISO-8601 duration parser: anything
// else is a document this service must not guess at.
func parseResolution(s string) (time.Duration, error) {
	switch s {
	case "PT15M":
		return 15 * time.Minute, nil
	case "PT30M":
		return 30 * time.Minute, nil
	case "PT60M", "PT1H":
		return time.Hour, nil
	case "P1D":
		return 24 * time.Hour, nil
	case "P7D":
		return 7 * 24 * time.Hour, nil
	}

	return 0, fmt.Errorf("%w: unsupported resolution %q", consumption.ErrMalformed, s)
}

// finite rejects the quantities strconv.ParseFloat accepts but a reading
// must never carry.
func finite(name string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("%w: %s is not finite", consumption.ErrMalformed, name)
	}

	return nil
}
