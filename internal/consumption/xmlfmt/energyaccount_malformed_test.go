package xmlfmt_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/pytsekas/experiment-go/internal/consumption"
	"github.com/pytsekas/experiment-go/internal/consumption/xmlfmt"
)

// eaDoc wraps one TimeSeries body in a minimal energy-account document.
func eaDoc(timeSeries string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<EnergyAccount_MarketDocument xmlns="` + xmlfmt.EnergyAccountNamespace + `">
  <mRID>2026-08-16T11:45:22Z</mRID>
` + timeSeries + `
</EnergyAccount_MarketDocument>`
}

const eaGoodPeriod = `    <Period>
      <timeInterval>
        <start>2026-08-16T07:00Z</start>
        <end>2026-08-16T08:00Z</end>
      </timeInterval>
      <resolution>PT15M</resolution>
      <Point>
        <position>1</position>
        <in_Quantity.quantity>1.000</in_Quantity.quantity>
      </Point>
    </Period>`

func TestEnergyAccountMalformed(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		// The TimeSeries mRID in this format is a per-document counter, so
		// a missing metering point must be rejected rather than fall back
		// to it and write rows keyed "1", "2", ...
		"no metering point": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
` + eaGoodPeriod + `
  </TimeSeries>`),

		"no unit": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
` + eaGoodPeriod + `
  </TimeSeries>`),

		"unsupported resolution": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT7M</resolution>
      <Point><position>1</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		"no resolution": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <Point><position>1</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		"unparseable period start": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>not-a-time</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		"non-positive position": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>0</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		// A present-but-empty quantity is a defective document, not a
		// metered zero: Go's xml decoder maps an empty body to 0 for a
		// float field, which would fabricate a reading the document never
		// made. Both spellings must be rejected alike.
		"self-closing quantity": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity/></Point>
    </Period>
  </TimeSeries>`),

		"empty quantity": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity></in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		"blank quantity": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity>   </in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		"non-numeric quantity": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity>NaN</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		// A position far enough past the period start to overflow the
		// int64 nanosecond offset, which would otherwise wrap to a
		// plausible-looking timestamp that Validate cannot catch.
		"position overflows the interval offset": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>999999999</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
    </Period>
  </TimeSeries>`),

		// Truncated: no closing root element.
		"truncated": strings.TrimSuffix(eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
`+eaGoodPeriod+`
  </TimeSeries>`), "\n</EnergyAccount_MarketDocument>"),
	}

	for name, doc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, err := parseStringWith(t, doc, eaRegistry(5000))
			if !errors.Is(err, consumption.ErrMalformed) {
				t.Fatalf("got %v, want ErrMalformed", err)
			}
		})
	}
}

// TestEnergyAccountOutOfOrderIsMalformed mirrors the ESMP guard: a streamed
// decode cannot apply a scalar that arrives after the element which needed
// it, so such a document is rejected rather than silently misparsed.
func TestEnergyAccountOutOfOrderIsMalformed(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"metering point after Period": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
` + eaGoodPeriod + `
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
  </TimeSeries>`),

		"resolution after Point": eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID codingScheme="A01">38ZEE-1</marketEvaluationPoint.mRID>
    <Period>
      <timeInterval><start>2026-08-16T07:00Z</start></timeInterval>
      <resolution>PT15M</resolution>
      <Point><position>1</position><in_Quantity.quantity>1.0</in_Quantity.quantity></Point>
      <resolution>PT60M</resolution>
    </Period>
  </TimeSeries>`),
	}

	for name, doc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, err := parseStringWith(t, doc, eaRegistry(5000))
			if !errors.Is(err, consumption.ErrMalformed) {
				t.Fatalf("got %v, want ErrMalformed", err)
			}
		})
	}
}

// TestEnergyAccountBatching checks that a Point's quantities can straddle a
// batch boundary: batches are capped, and every reading still arrives.
func TestEnergyAccountBatching(t *testing.T) {
	t.Parallel()

	got, sizes, err := parseFileWith(t, "energyaccount-valid.xml", eaRegistry(3))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(got) != 20 {
		t.Fatalf("got %d readings, want 20", len(got))
	}
	for i, n := range sizes {
		if n > 3 {
			t.Errorf("batch %d holds %d readings, want at most 3", i, n)
		}
	}
}

// TestEnergyAccountDoesNotStopAtANestedRootName covers a silent-truncation
// trap: the streaming loop used to end on any element whose local name
// matched the root, at any depth and in any namespace. A document carrying
// one mid-stream would be parsed halfway and still reported as stored, which
// is worse than an error because nothing anywhere records the loss.
func TestEnergyAccountDoesNotStopAtANestedRootName(t *testing.T) {
	t.Parallel()

	doc := eaDoc(`  <TimeSeries>
    <mRID>1</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID>38ZEE-1</marketEvaluationPoint.mRID>
` + eaGoodPeriod + `
  </TimeSeries>
  <docStatus><EnergyAccount_MarketDocument xmlns="urn:other"/></docStatus>
  <TimeSeries>
    <mRID>2</mRID>
    <measure_Unit.name>KWH</measure_Unit.name>
    <marketEvaluationPoint.mRID>38ZEE-2</marketEvaluationPoint.mRID>
` + eaGoodPeriod + `
  </TimeSeries>`)

	got, _, err := parseStringWith(t, doc, eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d readings, want 2 — the parse stopped at the nested element", len(got))
	}
	if got[1].MeteringPointID != "38ZEE-2" {
		t.Errorf("second reading: got meter %q, want 38ZEE-2", got[1].MeteringPointID)
	}
}

// TestEnergyAccountIgnoresANestedTimeSeries is the other side of the same
// guard: only the root's own children are series, so an element that merely
// shares the name deeper in the tree must not inject readings.
func TestEnergyAccountIgnoresANestedTimeSeries(t *testing.T) {
	t.Parallel()

	doc := eaDoc(`  <docStatus>
    <TimeSeries>
      <mRID>1</mRID>
      <measure_Unit.name>KWH</measure_Unit.name>
      <marketEvaluationPoint.mRID>38ZEE-INJECTED</marketEvaluationPoint.mRID>
` + eaGoodPeriod + `
    </TimeSeries>
  </docStatus>`)

	got, _, err := parseStringWith(t, doc, eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d readings, want 0: %+v", len(got), got)
	}
}
