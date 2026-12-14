package arrivals

import (
	"math"
	"testing"
)

func TestKeptObserveResidual_IdenticalObservations(t *testing.T) {
	var k kept

	for range 10 {
		k.observeResidual(60)
	}

	if k.varianceRuns != 10 {
		t.Fatalf("varianceRuns = %d, want 10", k.varianceRuns)
	}
	if math.Abs(k.residualMean-60) > 1e-9 {
		t.Fatalf("residualMean = %f, want 60", k.residualMean)
	}
	if math.Abs(k.residualVariance) > 1e-9 {
		t.Fatalf("residualVariance = %f, want 0", k.residualVariance)
	}
}

func TestKeptObserveResidual_SameMeanDifferentSpread(t *testing.T) {
	var predictable, variable kept

	for range 4 {
		predictable.observeResidual(60)
	}

	for _, residual := range []float64{30, 90, 30, 90} {
		variable.observeResidual(residual)
	}

	if math.Abs(predictable.residualMean-variable.residualMean) > 1e-9 {
		t.Fatalf(
			"means differ: predictable=%f variable=%f",
			predictable.residualMean,
			variable.residualMean,
		)
	}

	if math.Abs(predictable.residualVariance) > 1e-9 {
		t.Fatalf(
			"predictable variance = %f, want 0",
			predictable.residualVariance,
		)
	}

	if math.Abs(variable.residualVariance-900) > 1e-9 {
		t.Fatalf(
			"variable variance = %f, want 900",
			variable.residualVariance,
		)
	}

	if variable.residualVariance <= predictable.residualVariance {
		t.Fatal("more variable observations should have higher variance")
	}
}

func TestKeptObserveResidual_AdaptsAfterMaxRuns(t *testing.T) {
	var k kept

	for range MaxRuns {
		k.observeResidual(10)
	}

	if k.varianceRuns != MaxRuns {
		t.Fatalf("varianceRuns = %d, want %d", k.varianceRuns, MaxRuns)
	}

	k.observeResidual(110)

	if k.varianceRuns != MaxRuns {
		t.Fatalf(
			"varianceRuns after cap = %d, want %d",
			k.varianceRuns,
			MaxRuns,
		)
	}

	// With a 1/50 update:
	// mean = 10 + (110-10)/50 = 12
	// variance = (49/50) * (0 + (1/50)*100^2) = 196
	if math.Abs(k.residualMean-12) > 1e-9 {
		t.Fatalf("residualMean = %f, want 12", k.residualMean)
	}

	if math.Abs(k.residualVariance-196) > 1e-9 {
		t.Fatalf("residualVariance = %f, want 196", k.residualVariance)
	}
}

func TestKeptObserveResidual_InitializesFromUnknown(t *testing.T) {
	// A legacy row has no variance history. Its first new observation
	// establishes the residual mean but cannot establish any spread.
	k := kept{
		runs:      50,
		took:      360,
		scheduled: 300,
	}

	k.observeResidual(75)

	if k.varianceRuns != 1 {
		t.Fatalf("varianceRuns = %d, want 1", k.varianceRuns)
	}
	if math.Abs(k.residualMean-75) > 1e-9 {
		t.Fatalf("residualMean = %f, want 75", k.residualMean)
	}
	if math.Abs(k.residualVariance) > 1e-9 {
		t.Fatalf("residualVariance = %f, want 0", k.residualVariance)
	}
}
