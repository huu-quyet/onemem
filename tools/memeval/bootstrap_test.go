package main

import (
	"fmt"
	"math"
	"testing"
)

func TestBootstrapMatchesTheKnownBinomialInterval(t *testing.T) {
	var obs []observation
	for i := range 400 {
		obs = append(obs, observation{Cluster: fmt.Sprint(i), Value: float64(i % 2)})
	}
	got := clusterBootstrap(obs)
	// 400 independent coin flips: standard error 0.025, so 0.5 ± 0.049.
	if got.Mean != 0.5 || math.Abs(*got.Low-0.451) > 0.006 || math.Abs(*got.High-0.549) > 0.006 {
		t.Fatalf("interval = %v [%v, %v]", got.Mean, *got.Low, *got.High)
	}
	again := clusterBootstrap(obs)
	if *again.Low != *got.Low || *again.High != *got.High {
		t.Fatal("the interval changed between two identical calls")
	}
}

func TestBootstrapResamplesConversationsNotQuestions(t *testing.T) {
	// Ten conversations, each all right or all wrong: 400 questions carry the
	// information of 10, so the interval must be far wider than ± 0.049.
	var obs []observation
	for i := range 400 {
		obs = append(obs, observation{Cluster: fmt.Sprint(i % 10), Value: float64(i % 10 % 2)})
	}
	got := clusterBootstrap(obs)
	if got.Clusters != 10 || *got.High-*got.Low < 0.5 {
		t.Fatalf("clusters %d, width %v", got.Clusters, *got.High-*got.Low)
	}
}

func TestBootstrapOmitsAnIntervalItCannotEstimate(t *testing.T) {
	got := clusterBootstrap([]observation{{"a", 1}, {"a", 0}, {"b", 1}})
	if got.Low != nil || got.High != nil || got.N != 3 || got.Clusters != 2 {
		t.Fatalf("got %+v", got)
	}
	if empty := clusterBootstrap(nil); empty.N != 0 || empty.Low != nil {
		t.Fatalf("empty = %+v", empty)
	}
	same := clusterBootstrap([]observation{{"a", 1}, {"b", 1}, {"c", 1}, {"d", 1}, {"e", 1}})
	if *same.Low != 1 || *same.High != 1 {
		t.Fatalf("constant input = %+v", same)
	}
}
