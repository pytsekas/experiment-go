package xmlfmt_test

import (
	"testing"
	"time"

	"github.com/pytsekas/experiment-go/internal/consumption"
	"github.com/pytsekas/experiment-go/internal/consumption/xmlfmt"
)

// eaRegistry returns a registry holding only the EnergyAccount parser.
func eaRegistry(batchRows int) *consumption.Registry {
	reg := consumption.NewRegistry()
	xmlfmt.NewEnergyAccount(batchRows).Register(reg)

	return reg
}

func TestEnergyAccountParseValid(t *testing.T) {
	t.Parallel()

	got, _, err := parseFileWith(t, "energyaccount-valid.xml", eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	// 2 gross-only points x2, 2 full points x4, 1 net-only point x2,
	// then the restatement pair: 1 full point x4 + 1 net-only point x2.
	if len(got) != 20 {
		t.Fatalf("got %d readings, want 20", len(got))
	}

	want := consumption.Reading{
		MeteringPointID: "EE-METER-1",
		Start:           time.Date(2026, 8, 16, 7, 0, 0, 0, time.UTC),
		Resolution:      15 * time.Minute,
		Value:           0.733,
		Unit:            "KWH",
		Quality:         consumption.QualityMeasured,
		Direction:       consumption.DirectionConsumption,
		Measure:         consumption.MeasureGross,
	}
	if got[0] != want {
		t.Fatalf("first reading:\n got %+v\nwant %+v", got[0], want)
	}

	// out_Quantity of the same point is the production side of that interval.
	if got[1].Direction != consumption.DirectionProduction || got[1].Measure != consumption.MeasureGross {
		t.Errorf("second reading: got %s/%s, want production/gross", got[1].Direction, got[1].Measure)
	}
	if !got[1].Start.Equal(want.Start) {
		t.Errorf("second reading start: got %s, want %s", got[1].Start, want.Start)
	}

	// Position 2 sits one resolution after the period start.
	if w := time.Date(2026, 8, 16, 7, 15, 0, 0, time.UTC); !got[2].Start.Equal(w) {
		t.Errorf("third reading start: got %s, want %s", got[2].Start, w)
	}
}

// TestEnergyAccountCarriesNetSeparately is the test that pins the modelling
// decision: netIn is not max(in-out,0) in real documents, so it has to reach
// BigQuery as its own row rather than be recomputed from the gross pair.
func TestEnergyAccountCarriesNetSeparately(t *testing.T) {
	t.Parallel()

	got, _, err := parseFileWith(t, "energyaccount-valid.xml", eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	start := time.Date(2026, 8, 16, 7, 0, 0, 0, time.UTC)
	byKey := map[string]float64{}
	for _, r := range got {
		if r.MeteringPointID == "EE-METER-2" && r.Start.Equal(start) {
			byKey[r.Measure+"/"+r.Direction] = r.Value
		}
	}

	want := map[string]float64{
		consumption.MeasureGross + "/" + consumption.DirectionConsumption: 208.100,
		consumption.MeasureGross + "/" + consumption.DirectionProduction:  4.100,
		consumption.MeasureNet + "/" + consumption.DirectionConsumption:   75.934,
		consumption.MeasureNet + "/" + consumption.DirectionProduction:    0.000,
	}
	if len(byKey) != len(want) {
		t.Fatalf("got %d rows for the interval, want %d: %v", len(byKey), len(want), byKey)
	}
	for k, v := range want {
		if byKey[k] != v {
			t.Errorf("%s: got %v, want %v", k, byKey[k], v)
		}
	}
}

// TestEnergyAccountNetOnlyPointEmitsOnlyNet covers the restatement series the
// sample carries for three meters: a Point with no in/out must not be read as
// a gross zero, which would fabricate a reading the document never made.
func TestEnergyAccountNetOnlyPointEmitsOnlyNet(t *testing.T) {
	t.Parallel()

	got, _, err := parseFileWith(t, "energyaccount-valid.xml", eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	var rows []consumption.Reading
	for _, r := range got {
		if r.MeteringPointID == "EE-METER-3" {
			rows = append(rows, r)
		}
	}

	if len(rows) != 2 {
		t.Fatalf("got %d readings for the net-only series, want 2: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.Measure != consumption.MeasureNet {
			t.Errorf("got measure %q, want net", r.Measure)
		}
	}
}

// TestEnergyAccountEmitsBothSidesOfARestatement pins the shape three meters
// in the real sample have: the same meter and interval stated twice, once in
// full and once as a net-only restatement. The parser's job is to emit both
// rows faithfully; choosing between them belongs to the readings_current
// view, which is why they must not be collapsed here.
func TestEnergyAccountEmitsBothSidesOfARestatement(t *testing.T) {
	t.Parallel()

	got, _, err := parseFileWith(t, "energyaccount-valid.xml", eaRegistry(5000))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	start := time.Date(2026, 8, 16, 7, 0, 0, 0, time.UTC)

	var netProduction []float64
	for _, r := range got {
		if r.MeteringPointID == "EE-METER-4" && r.Start.Equal(start) &&
			r.Measure == consumption.MeasureNet && r.Direction == consumption.DirectionProduction {
			netProduction = append(netProduction, r.Value)
		}
	}

	want := []float64{452.500, 460.250}
	if len(netProduction) != len(want) {
		t.Fatalf("got %d net/production rows for the restated interval, want %d: %v", len(netProduction), len(want), netProduction)
	}
	for i, v := range want {
		if netProduction[i] != v {
			t.Errorf("row %d: got %v, want %v", i, netProduction[i], v)
		}
	}
}
