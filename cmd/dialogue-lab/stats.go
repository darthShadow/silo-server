package main

import (
	"maps"
	"math"
	"slices"
)

// sortedKeys returns the keys of m in order.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// percentile returns the p-th percentile (nearest rank) of values, which it
// sorts; 0 for no values.
func percentile[T int | float64](values []T, p float64) T {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := max(int(math.Ceil(p/100*float64(len(sorted)))), 1)
	return sorted[rank-1]
}

// upperBound95 is the one-sided 95% upper confidence bound of an error rate
// after failures errors in n trials: 1 - 0.05^(1/n) for no errors, else the
// Clopper-Pearson bound, the rate at which seeing failures or fewer has
// probability 5%.
func upperBound95(failures, n int) float64 {
	if n <= 0 {
		return 1
	}
	if failures == 0 {
		return 1 - math.Pow(0.05, 1/float64(n))
	}
	lo, hi := float64(failures)/float64(n), 1.0
	for range 100 {
		mid := (lo + hi) / 2
		if binomialCDF(failures, n, mid) > 0.05 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

// binomialCDF is the probability of k or fewer successes in n trials of
// probability p.
func binomialCDF(k, n int, p float64) float64 {
	var sum float64
	lgN, _ := math.Lgamma(float64(n + 1))
	for i := 0; i <= k; i++ {
		lgI, _ := math.Lgamma(float64(i + 1))
		lgNI, _ := math.Lgamma(float64(n - i + 1))
		sum += math.Exp(lgN - lgI - lgNI + float64(i)*math.Log(p) + float64(n-i)*math.Log(1-p))
	}
	return sum
}
