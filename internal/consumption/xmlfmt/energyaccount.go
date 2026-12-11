package xmlfmt

import (
	"context"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

// EnergyAccountNamespace is the ENTSO-E energy-account document namespace.
const EnergyAccountNamespace = "urn:iec62325.351:tc57wg16:451-4:energyaccountdocument:4:0"

// EnergyAccount parses ENTSO-E energy-account (451-4) market documents as a
// stream, one TimeSeries at a time.
//
// It differs from ESMP in what a Point carries. ESMP has one <quantity>; an
// energy-account Point has up to four, a gross pair (in/out) and a netted
// pair (netIn/netOut), so one Point becomes up to four readings that share a
// metering point and interval and differ in Direction and Measure.
//
// The netted pair is carried rather than derived because sources do not net
// by subtraction: real documents report out=201.367 with netOut=71.917 for
// the same point. Absent quantities are dropped rather than read as zero — a
// Point stating only the netted pair is a genuine document shape, and
// emitting gross zeros for it would fabricate readings.
type EnergyAccount struct {
	batchRows int
}

var _ consumption.Parser = EnergyAccount{}

// NewEnergyAccount returns a parser emitting batches of at most batchRows
// readings.
func NewEnergyAccount(batchRows int) EnergyAccount {
	if batchRows <= 0 {
		batchRows = defaultBatchRows
	}

	return EnergyAccount{batchRows: batchRows}
}

// Register binds the parser to the energy-account root element.
func (p EnergyAccount) Register(r *consumption.Registry) {
	r.Register(EnergyAccountNamespace, "EnergyAccount_MarketDocument", p)
}

// eaPoint mirrors one Point. Every quantity is a *string rather than a
// *float64 so that "absent" stays distinguishable from a metered 0.000:
// encoding/xml maps an empty element body to 0 for a float field while still
// allocating the pointer, so <in_Quantity.quantity/> would otherwise be
// indistinguishable from a stated zero and fabricate a reading. Decoding the
// text and converting it in eaValue keeps that distinction and rejects a
// non-finite quantity at the same point.
type eaPoint struct {
	Position int     `xml:"position"`
	In       *string `xml:"in_Quantity.quantity"`
	Out      *string `xml:"out_Quantity.quantity"`
	NetIn    *string `xml:"netIn_Quantity.quantity"`
	NetOut   *string `xml:"netOut_Quantity.quantity"`
}

// eaValue converts one stated quantity. A present but empty or non-numeric
// body is a defective document rather than a zero, and NaN/Inf are rejected
// here so they never reach the sink: strconv.ParseFloat accepts both.
func eaValue(name string, raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("%w: %s is empty", consumption.ErrMalformed, name)
	}

	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s %q: %w", consumption.ErrMalformed, name, trimmed, err)
	}
	if err := finite(name, v); err != nil {
		return 0, err
	}

	return v, nil
}

// Parse implements consumption.Parser.
func (p EnergyAccount) Parse(ctx context.Context, d *xml.Decoder, root xml.StartElement, emit func([]consumption.Reading) error) error {
	return streamDocument(ctx, d, root, p.batchRows, emit, p.parseTimeSeries)
}

// parseTimeSeries streams one TimeSeries element's children. Like the ESMP
// parser it leans on the schema's fixed order — the scalars, then Period —
// and rejects a scalar arriving after the Period that would have needed it
// rather than silently applying it to nothing.
//
// The metering point is the flat marketEvaluationPoint.mRID element. Unlike
// ESMP there is no fallback to the TimeSeries mRID, which in this format is
// a per-document counter ("1", "2", ...) and not an identifier any consumer
// could join on.
func (p EnergyAccount) parseTimeSeries(d *xml.Decoder, batch *[]consumption.Reading, total *int, flush func() error) error {
	var (
		unit, meter string
		periodSeen  bool
	)

	for {
		tok, err := d.Token()
		if err != nil {
			return fmt.Errorf("%w: decoding TimeSeries: %w", consumption.ErrMalformed, err)
		}

		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "TimeSeries" {
				return nil
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "measure_Unit.name", "marketEvaluationPoint.mRID":
				if periodSeen {
					return fmt.Errorf("%w: %s after Period in TimeSeries", consumption.ErrMalformed, t.Name.Local)
				}

				target := &unit
				if t.Name.Local == "marketEvaluationPoint.mRID" {
					target = &meter
				}
				if err := d.DecodeElement(target, &t); err != nil {
					return fmt.Errorf("%w: decoding %s: %w", consumption.ErrMalformed, t.Name.Local, err)
				}
			case "Period":
				periodSeen = true

				if err := p.parsePeriod(d, meter, unit, batch, total, flush); err != nil {
					return err
				}
			default:
				if err := d.Skip(); err != nil {
					return fmt.Errorf("%w: skipping TimeSeries child %s: %w", consumption.ErrMalformed, t.Name.Local, err)
				}
			}
		}
	}
}

// parsePeriod streams one Period: the timeInterval and resolution scalars,
// then each Point decoded and expanded into readings one at a time, so
// memory stays proportional to a batch rather than to the point count.
func (p EnergyAccount) parsePeriod(d *xml.Decoder, meter, unit string, batch *[]consumption.Reading, total *int, flush func() error) error {
	var (
		startTime          time.Time
		resolution         time.Duration
		haveStart, haveRes bool
		pointSeen          bool
	)

	for {
		tok, err := d.Token()
		if err != nil {
			return fmt.Errorf("%w: decoding Period: %w", consumption.ErrMalformed, err)
		}

		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "Period" {
				return nil
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "timeInterval", "resolution":
				if pointSeen {
					return fmt.Errorf("%w: %s after Point in Period", consumption.ErrMalformed, t.Name.Local)
				}

				switch t.Name.Local {
				case "timeInterval":
					var interval timeIntervalStart
					if decErr := d.DecodeElement(&interval, &t); decErr != nil {
						return fmt.Errorf("%w: decoding timeInterval: %w", consumption.ErrMalformed, decErr)
					}

					startTime, err = time.Parse(time.RFC3339, normaliseInstant(interval.Start))
					if err != nil {
						return fmt.Errorf("%w: period start %q: %w", consumption.ErrMalformed, interval.Start, err)
					}
					haveStart = true
				case "resolution":
					var raw string
					if decErr := d.DecodeElement(&raw, &t); decErr != nil {
						return fmt.Errorf("%w: decoding resolution: %w", consumption.ErrMalformed, decErr)
					}

					resolution, err = parseResolution(raw)
					if err != nil {
						return err
					}
					haveRes = true
				}
			case "Point":
				if !pointSeen {
					if err := requirePointContext(meter, unit, haveStart, haveRes); err != nil {
						return err
					}
					pointSeen = true
				}

				var point eaPoint
				if err := d.DecodeElement(&point, &t); err != nil {
					return fmt.Errorf("%w: decoding Point: %w", consumption.ErrMalformed, err)
				}

				if err := p.appendPoint(point, meter, unit, startTime, resolution, batch, total, flush); err != nil {
					return err
				}
			default:
				if err := d.Skip(); err != nil {
					return fmt.Errorf("%w: skipping Period child %s: %w", consumption.ErrMalformed, t.Name.Local, err)
				}
			}
		}
	}
}

// eaQuantity is one of a Point's four quantities, paired with the dimensions
// that tell it apart from the other three.
type eaQuantity struct {
	name      string
	raw       *string
	direction string
	measure   string
}

// appendPoint expands one Point into a reading per quantity it states,
// flushing the batch whenever it reaches batchRows.
func (p EnergyAccount) appendPoint(point eaPoint, meter, unit string, startTime time.Time, resolution time.Duration, batch *[]consumption.Reading, total *int, flush func() error) error {
	if point.Position < 1 {
		return fmt.Errorf("%w: point position %d must be positive", consumption.ErrMalformed, point.Position)
	}

	start, err := intervalStart(startTime, point.Position, resolution)
	if err != nil {
		return err
	}

	quantities := [...]eaQuantity{
		{"in_Quantity.quantity", point.In, consumption.DirectionConsumption, consumption.MeasureGross},
		{"out_Quantity.quantity", point.Out, consumption.DirectionProduction, consumption.MeasureGross},
		{"netIn_Quantity.quantity", point.NetIn, consumption.DirectionConsumption, consumption.MeasureNet},
		{"netOut_Quantity.quantity", point.NetOut, consumption.DirectionProduction, consumption.MeasureNet},
	}

	for _, q := range quantities {
		if q.raw == nil {
			continue
		}

		value, err := eaValue(q.name, *q.raw)
		if err != nil {
			return err
		}

		*total++
		if *total > maxReadingsPerDocument {
			return fmt.Errorf("%w: more than %d readings in one document", consumption.ErrMalformed, maxReadingsPerDocument)
		}

		*batch = append(*batch, consumption.Reading{
			MeteringPointID: meter,
			Start:           start,
			Resolution:      resolution,
			Value:           value,
			Unit:            unit,
			// The format carries no per-point quality element; a stated
			// quantity is what the source settled on.
			Quality:   consumption.QualityMeasured,
			Direction: q.direction,
			Measure:   q.measure,
		})

		if len(*batch) >= p.batchRows {
			if err := flush(); err != nil {
				return err
			}
		}
	}

	return nil
}
