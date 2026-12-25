package main

import (
	"math/rand/v2"
	"sort"
)

const (
	bootstrapResamples = 10_000
	bootstrapSeed      = 20251225
	// minClusters is the fewest independent units an interval is worth
	// printing for: resampling one or two of them mostly repeats the input.
	minClusters = 5
)

// observation is one scored question. Questions that share a haystack are not
// independent (one badly ingested conversation moves all of them), so they are
// resampled together as one cluster.
type observation struct {
	Cluster string
	Value   float64
}

// interval is a mean with its 95% percentile-bootstrap bounds. Low and High are
// nil when there are too few clusters to estimate them.
type interval struct {
	Mean     float64  `json:"mean"`
	Low      *float64 `json:"ci95_low,omitempty"`
	High     *float64 `json:"ci95_high,omitempty"`
	N        int      `json:"questions"`
	Clusters int      `json:"clusters"`
}

// clusterBootstrap resamples whole clusters with replacement. The statistic is
// the mean over questions, so a long conversation keeps its weight. The seed is
// fixed: the same input always gives the same interval.
func clusterBootstrap(obs []observation) interval {
	type cell struct {
		sum float64
		n   int
	}
	cells := map[string]*cell{}
	names := []string{}
	total := cell{}
	for _, o := range obs {
		c := cells[o.Cluster]
		if c == nil {
			c = &cell{}
			cells[o.Cluster] = c
			names = append(names, o.Cluster)
		}
		c.sum += o.Value
		c.n++
		total.sum += o.Value
		total.n++
	}
	out := interval{N: total.n, Clusters: len(names)}
	if total.n == 0 {
		return out
	}
	out.Mean = total.sum / float64(total.n)
	if len(names) < minClusters {
		return out
	}
	sort.Strings(names)
	flat := make([]cell, len(names))
	for i, name := range names {
		flat[i] = *cells[name]
	}
	rng := rand.New(rand.NewPCG(bootstrapSeed, uint64(len(flat))))
	means := make([]float64, bootstrapResamples)
	for i := range means {
		draw := cell{}
		for range flat {
			c := flat[rng.IntN(len(flat))]
			draw.sum += c.sum
			draw.n += c.n
		}
		means[i] = draw.sum / float64(draw.n)
	}
	sort.Float64s(means)
	low := means[bootstrapResamples*25/1000]
	high := means[bootstrapResamples*975/1000-1]
	out.Low, out.High = &low, &high
	return out
}
