// Copyright 2024 Miha Kralj
// SPDX-License-Identifier: Apache-2.0
//
// Go adaptation of QuanTAlib's JMA at c6ffb9f48731211c8240b58ce462bae430923843.
// See LICENSE for the upstream license.

// Package smooth provides streaming filters for derived presentation series.
// Filtered values must not replace measured telemetry, alerts, or exports.
package smooth

import (
	"errors"
	"math"
)

const (
	deviationSize      = 10
	volatilitySize     = 128
	coreLo             = 32
	coreHi             = 96
	coreSize           = coreHi - coreLo + 1
	sumRefreshInterval = 1024
)

var (
	ErrNonFinite     = errors.New("smooth: JMA sample must be finite")
	ErrOverflow      = errors.New("smooth: JMA arithmetic overflow; filter reset")
	errUninitialized = errors.New("smooth: JMA must be constructed with NewJMA")
)

type jmaParameters struct {
	phase, logParam, exponent                       float64
	lengthDivider, logLengthDivider, logSqrtDivider float64
}

// JMA is a causal Jurik moving average with QuanTAlib's fixed 10-sample
// deviation mean and 128-sample trimmed volatility estimator.
//
// Update is allocation-free and O(1) in both period and stream length.
// Rank maintenance can move up to 127 entries, but that bound is fixed:
// this is not an O(1) order-statistic algorithm for arbitrary window sizes.
// A JMA belongs to one uniformly sampled series and is not concurrency-safe.
// Construct it with NewJMA; its zero value is not ready for use.
type JMA struct {
	params                        jmaParameters
	initialized                   bool
	upper, lower                  float64
	c0, c8, a8, last              float64
	deviations                    [deviationSize]float64
	deviationHead, deviationCount int
	deviationSum                  float64
	volatility                    volatilityWindow
}

// NewJMA creates a filter with period >= 1. Phase is clamped to [-100, 100]
// as in QuanTAlib; -100 reduces overshoot at the expense of some lag.
// Period is in samples, not seconds. The first sample seeds the output.
func NewJMA(period, phase int) (*JMA, error) {
	if period < 1 {
		return nil, errors.New("smooth: JMA period must be at least 1")
	}
	length := (float64(period) - 1) / 2
	if period == 1 {
		length = 1e-10
	}
	logParam := math.Max(math.Log(math.Sqrt(length))/math.Log(2)+2, 0)
	sqrtParam := math.Sqrt(length) * logParam
	length *= 0.9
	divider := length / (length + 2)
	return &JMA{
		params: jmaParameters{
			phase:            float64(max(-100, min(100, phase)))*0.01 + 1.5,
			logParam:         logParam,
			exponent:         math.Max(logParam-2, 0.5),
			lengthDivider:    divider,
			logLengthDivider: math.Log(math.Max(divider, 1e-12)),
			logSqrtDivider:   math.Log(math.Max(sqrtParam/(sqrtParam+1), 1e-12)),
		},
	}, nil
}

// Reset discards history while retaining period and phase.
// Call it at gaps, counter resets, or changes in sampling cadence.
func (j *JMA) Reset() {
	*j = JMA{params: j.params}
}

// Update consumes exactly one new sample, never an animation frame or a replay.
// NaN/Inf returns ErrNonFinite without changing state; it is not forward-filled.
// Arithmetic overflow returns ErrOverflow and resets history. Errors return NaN.
// Output is not clamped: a presentation layer can apply physical bounds without
// feeding the clamped value back into the filter.
func (j *JMA) Update(value float64) (float64, error) {
	if j.params.lengthDivider == 0 {
		return math.NaN(), errUninitialized
	}
	if !finite(value) {
		return math.NaN(), ErrNonFinite
	}
	if !j.initialized {
		j.upper, j.lower, j.c0, j.last = value, value, value, value
		j.initialized = true
		return value, nil
	}

	absValue := math.Max(math.Abs(value-j.upper), math.Abs(value-j.lower))
	deviation := absValue + 1e-10
	sum := j.deviationSum + deviation
	if j.deviationCount == deviationSize {
		sum -= j.deviations[j.deviationHead]
	}
	if !finite(sum) {
		j.Reset()
		return math.NaN(), ErrOverflow
	}
	j.deviationSum = sum
	j.deviations[j.deviationHead] = deviation
	j.deviationHead = (j.deviationHead + 1) % deviationSize
	j.deviationCount = min(j.deviationCount+1, deviationSize)

	ref := j.volatility.push(sum / float64(j.deviationCount))
	if !finite(ref) {
		j.Reset()
		return math.NaN(), ErrOverflow
	}
	if ref <= 0 {
		ref = deviation
	}
	d := math.Pow(math.Max(absValue/ref, 0), j.params.exponent)
	d = math.Max(1, math.Min(d, j.params.logParam))
	adapt := math.Exp(j.params.logSqrtDivider * math.Sqrt(d))
	if value > j.upper {
		j.upper = value
	} else {
		j.upper = math.FMA(adapt, j.upper-value, value)
	}
	if value < j.lower {
		j.lower = value
	} else {
		j.lower = math.FMA(adapt, j.lower-value, value)
	}

	alpha := math.Exp(j.params.logLengthDivider * d)
	alpha2 := alpha * alpha
	c0 := math.FMA(j.c0, alpha, (1-alpha)*value)
	c8 := math.FMA(j.c8, j.params.lengthDivider, (1-j.params.lengthDivider)*(value-c0))
	coef := math.FMA(alpha, -2, alpha2+1)
	a8 := math.FMA(j.a8, alpha2, math.FMA(j.params.phase, c8, c0-j.last)*coef)
	result := j.last + a8
	if !finite(c0) || !finite(c8) || !finite(a8) || !finite(result) {
		j.Reset()
		return math.NaN(), ErrOverflow
	}
	j.c0, j.c8, j.a8, j.last = c0, c8, a8, result
	return result, nil
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// The two rank maps keep chronology and ordering separate; equal values have
// distinct slots, so expiring a duplicate cannot remove the wrong observation.
type volatilityWindow struct {
	values                     [volatilitySize]float64
	sortedToSlot, slotToSorted [volatilitySize]uint8
	count, oldest, sumTicks    int
	coreSum                    float64
}

func (w *volatilityWindow) at(rank int) float64 {
	return w.values[w.sortedToSlot[rank]]
}

func (w *volatilityWindow) gapAt(rank, hole int) float64 {
	if rank >= hole {
		rank++
	}
	return w.at(rank)
}

func (w *volatilityWindow) resync(from, to int) {
	for rank := from; rank <= to; rank++ {
		w.slotToSorted[w.sortedToSlot[rank]] = uint8(rank)
	}
}

func (w *volatilityWindow) recomputeSum() {
	w.coreSum = 0
	for rank := coreLo; rank <= coreHi; rank++ {
		w.coreSum += w.at(rank)
	}
}

func (w *volatilityWindow) push(value float64) float64 {
	if w.count < volatilitySize {
		return w.append(value)
	}
	oldSlot := w.oldest
	oldRank := int(w.slotToSorted[oldSlot])

	// Evaluate boundary crossings before mutating the ordered window.
	remove := 0.0
	if oldRank <= coreHi {
		displaced := w.values[oldSlot]
		if oldRank < coreLo {
			displaced = w.at(coreLo)
		}
		remove = w.at(coreHi+1) - displaced
	}

	lo, hi := 0, volatilitySize-1
	for lo < hi {
		mid := (lo + hi) / 2
		if w.gapAt(mid, oldRank) > value {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	newRank := lo
	insert := 0.0
	if newRank <= coreHi {
		entering := value
		if newRank < coreLo {
			entering = w.gapAt(coreLo-1, oldRank)
		}
		insert = entering - w.gapAt(coreHi, oldRank)
	}

	if newRank <= oldRank {
		copy(w.sortedToSlot[newRank+1:oldRank+1], w.sortedToSlot[newRank:oldRank])
	} else {
		copy(w.sortedToSlot[oldRank:newRank], w.sortedToSlot[oldRank+1:newRank+1])
	}
	w.sortedToSlot[newRank] = uint8(oldSlot)
	w.resync(min(oldRank, newRank), max(oldRank, newRank))
	w.values[oldSlot] = value
	w.oldest = (oldSlot + 1) % volatilitySize
	w.coreSum += remove + insert
	w.sumTicks++
	if w.sumTicks == sumRefreshInterval {
		w.recomputeSum()
		w.sumTicks = 0
	}
	return w.coreSum / coreSize
}

func (w *volatilityWindow) append(value float64) float64 {
	lo, hi := 0, w.count
	for lo < hi {
		mid := (lo + hi) / 2
		if w.at(mid) > value {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	copy(w.sortedToSlot[lo+1:w.count+1], w.sortedToSlot[lo:w.count])
	w.sortedToSlot[lo] = uint8(w.count)
	w.values[w.count] = value
	w.resync(lo, w.count)
	w.count++
	if w.count == volatilitySize {
		w.recomputeSum()
		return w.coreSum / coreSize
	}
	if w.count < 16 {
		return value
	}
	// C# Math.Round uses ties-to-even, which matters for odd warmup counts.
	size := max(5, int(math.RoundToEven(float64(w.count)*0.5)))
	start := (w.count - size) / 2
	sum := 0.0
	for rank := start; rank < start+size; rank++ {
		sum += w.at(rank)
	}
	return sum / float64(size)
}
