package smooth

import (
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"
)

func referenceSamples(n int) []float64 {
	result := make([]float64, n)
	seed := uint32(123456789)
	for i := range result {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		value := float64(int(seed%2001)-1000) / 8
		switch {
		case i < 32:
			value = 100
		case i < 64:
			value = 0
		case i < 96:
			value = float64(i-64) * 3
		case i < 160:
			value = 200
		case i%211 == 0:
			value += 10000
		}
		result[i] = value
	}
	return result
}

func newTestJMA(t testing.TB, period, phase int) *JMA {
	t.Helper()
	j, err := NewJMA(period, phase)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func updateTestJMA(t testing.TB, j *JMA, value float64) float64 {
	t.Helper()
	got, err := j.Update(value)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestJMAQuanTAlibParity(t *testing.T) {
	f, err := os.Open("testdata/jma-quantalib.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := csv.NewReader(f)
	reader.Comment = '#'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	input := referenceSamples(8192)
	var j *JMA
	next := 0
	parseInt := func(s string) int {
		t.Helper()
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	parseFloat := func(s string) float64 {
		t.Helper()
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, row := range rows[1:] {
		period, phase, index := parseInt(row[0]), parseInt(row[1]), parseInt(row[2])
		if index == 0 {
			j = newTestJMA(t, period, phase)
			next = 0
		}
		if input[index] != parseFloat(row[3]) {
			t.Fatalf("fixture input differs at %d", index)
		}
		var got float64
		for next <= index {
			got = updateTestJMA(t, j, input[next])
			next++
		}
		want := parseFloat(row[4])
		tolerance := 1e-9 * math.Max(1, math.Abs(want))
		if !finite(got) || math.Abs(got-want) > tolerance {
			t.Fatalf("JMA(%d,%d) sample %d: got %.17g, C# %.17g", period, phase, index, got, want)
		}
	}
}

// A deliberately slow oracle recomputes ordering and the trimmed sum from
// scratch, independently of the production rank maps and boundary deltas.
func sortedVolatility(values []float64, latest float64) float64 {
	n := len(values)
	if n < 16 {
		return latest
	}
	ordered := slices.Clone(values)
	slices.Sort(ordered)
	start, size := 32, 65
	if n < 128 {
		size = n / 2
		if n%4 == 3 {
			size++
		}
		start = (n - size) / 2
	}
	sum := 0.0
	for _, v := range ordered[start : start+size] {
		sum += v
	}
	return sum / float64(size)
}

func TestVolatilityMatchesSortedOracle(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	cases := []struct {
		name  string
		value func(int) float64
	}{
		{"equal", func(int) float64 { return 7 }},
		{"increasing", func(i int) float64 { return float64(i) }},
		{"decreasing", func(i int) float64 { return float64(20000 - i) }},
		{"extremes", func(i int) float64 { return float64(i%2) * 1e9 }},
		{"duplicate-ranks", func(int) float64 { return float64(rng.IntN(256)) / 8 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w volatilityWindow
			history := make([]float64, 0, volatilitySize)
			for i := range 20000 {
				value := tc.value(i)
				if len(history) == volatilitySize {
					copy(history, history[1:])
					history[len(history)-1] = value
				} else {
					history = append(history, value)
				}
				got := w.push(value)
				want := sortedVolatility(history, value)
				if got != want {
					t.Fatalf("sample %d: got %.17g, sorted oracle %.17g", i, got, want)
				}
				for rank := range w.count {
					slot := w.sortedToSlot[rank]
					if int(w.slotToSorted[slot]) != rank {
						t.Fatalf("sample %d: inverse rank map differs at %d", i, rank)
					}
					if rank > 0 && w.at(rank-1) > w.at(rank) {
						t.Fatalf("sample %d: rank order differs at %d", i, rank)
					}
				}
			}
		})
	}
}

func TestJMAResetAndInvalidSamples(t *testing.T) {
	j := newTestJMA(t, 8, -100)
	input := referenceSamples(3000)
	for _, value := range input {
		updateTestJMA(t, j, value)
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		before := *j
		got, err := j.Update(value)
		if !errors.Is(err, ErrNonFinite) || !math.IsNaN(got) || *j != before {
			t.Fatalf("invalid sample %v: got %v, err %v, state changed %v", value, got, err, *j != before)
		}
	}
	j.Reset()
	fresh := newTestJMA(t, 8, -100)
	for i, value := range input {
		got := updateTestJMA(t, j, value)
		want := updateTestJMA(t, fresh, value)
		if got != want {
			t.Fatalf("reset differs from fresh filter at %d: %g != %g", i, got, want)
		}
	}
}

func TestJMAParametersAndSeeding(t *testing.T) {
	for _, period := range []int{-1, 0} {
		if j, err := NewJMA(period, 0); err == nil || j != nil {
			t.Fatalf("period %d accepted", period)
		}
	}
	var zero JMA
	if got, err := zero.Update(1); err == nil || !math.IsNaN(got) {
		t.Fatal("uninitialized filter accepted input")
	}
	for _, period := range []int{1, 2, 8, 1000000} {
		for _, value := range []float64{0, -100, 1e9} {
			j := newTestJMA(t, period, -100)
			for i := range 256 {
				got := updateTestJMA(t, j, value)
				if math.Abs(got-value) > 1e-12*math.Max(1, math.Abs(value)) {
					t.Fatalf("period %d: constant %g changed to %g at %d", period, value, got, i)
				}
			}
		}
	}
	for _, phase := range []int{-200, 200} {
		j := newTestJMA(t, 8, phase)
		clamped := newTestJMA(t, 8, max(-100, min(100, phase)))
		for _, value := range referenceSamples(512) {
			if updateTestJMA(t, j, value) != updateTestJMA(t, clamped, value) {
				t.Fatalf("phase %d not clamped to QuanTAlib bounds", phase)
			}
		}
	}
}

func TestJMAOverflowResets(t *testing.T) {
	largeVolatility := make([]float64, 128)
	for i := range largeVolatility {
		largeVolatility[i] = float64(i%2) * 1e307
	}
	for name, input := range map[string][]float64{
		"band-subtraction": {math.MaxFloat64, -math.MaxFloat64},
		"volatility-sum":   largeVolatility,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJMA(t, 8, -100)
			for _, value := range input {
				got, err := j.Update(value)
				if err == nil {
					if !finite(got) {
						t.Fatal("non-finite output without an error")
					}
					continue
				}
				if !errors.Is(err, ErrOverflow) || !math.IsNaN(got) {
					t.Fatalf("overflow: got %v, err %v", got, err)
				}
				if got := updateTestJMA(t, j, 42); got != 42 {
					t.Fatalf("overflow poisoned subsequent output: %g", got)
				}
				return
			}
			t.Fatal("overflow not reported")
		})
	}
}

func TestJMAUpdateAllocations(t *testing.T) {
	j := newTestJMA(t, 8, -100)
	input := referenceSamples(4096)
	for _, value := range input {
		updateTestJMA(t, j, value)
	}
	i := 0
	allocs := testing.AllocsPerRun(4096, func() {
		if _, err := j.Update(input[i%len(input)]); err != nil {
			t.Fatal(err)
		}
		i++
	})
	if allocs != 0 {
		t.Fatalf("Update allocated %g times per sample", allocs)
	}
}

func BenchmarkJMAUpdate(b *testing.B) {
	input := referenceSamples(4096)
	for _, period := range []int{8, 1000, 1000000} {
		b.Run(fmt.Sprintf("period=%d", period), func(b *testing.B) {
			j := newTestJMA(b, period, -100)
			for _, value := range input {
				updateTestJMA(b, j, value)
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				if _, err := j.Update(input[i%len(input)]); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}
