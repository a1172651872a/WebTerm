package main

import "testing"

func TestParseNVIDIACSV(t *testing.T) {
	items := parseNVIDIACSV("0, NVIDIA RTX, 55, 42, 8192, 1024, 30, 120.5, 250\n")
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	if items[0]["name"] != "NVIDIA RTX" || items[0]["temperature_c"] != float64(55) || items[0]["utilization_percent"] != float64(42) || items[0]["power_watts"] != 120.5 {
		t.Fatalf("parsed gpu: %+v", items[0])
	}
}
