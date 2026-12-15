package outcome

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// StartSet is startSet, for the tests of the packages that make a keeper.
var StartSet = startSet

// DropPhoneSeries drops every router_phone_ series, so a test can see what a constructor makes.
func DropPhoneSeries() error {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		return err
	}
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "router_phone_") {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == "vendor" {
					only := prometheus.Labels{"vendor": pair.GetValue()}
					callOutcomes.DeletePartialMatch(only)
					sipResponses.DeletePartialMatch(only)
					postDialDelay.DeletePartialMatch(only)
					shortCalls.DeletePartialMatch(only)
				}
			}
		}
	}
	return nil
}

// PhoneSeries is every phone series in the registry /metrics serves, by vendor, as seriesOf
// reads them.
func PhoneSeries(t *testing.T) map[string]map[string]float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]float64{}
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "router_phone_") {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == "vendor" && got[pair.GetValue()] == nil {
					got[pair.GetValue()] = seriesOf(t, pair.GetValue())
				}
			}
		}
	}
	return got
}
