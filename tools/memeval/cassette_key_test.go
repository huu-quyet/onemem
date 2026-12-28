package main

import "testing"

func TestCassetteKeyIgnoresWhichIdsARunDrew(t *testing.T) {
	const a, b, c, d = "01a2ac00-97f5-74a7-acaa-6cdd071cd34c", "01a2abfe-5c7d-7a97-96b6-dcb6f1259bd9",
		"01a2ac01-2a86-79e8-95e3-9cbbe787eebd", "01a2abff-6858-7edb-a2cb-6b561bb718fe"
	key := func(s string) string { return cassetteKey("chat", "m", s) }
	if key(a+" x "+b+" "+a) != key(c+" x "+d+" "+c) {
		t.Fatal("the same request with other ids has another key")
	}
	if key(a+" x "+a) == key(a+" x "+b) || key(a+" x") == key(a+" y") {
		t.Fatal("two different requests share a key")
	}
}
