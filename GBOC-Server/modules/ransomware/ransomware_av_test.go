package ransomware

import "testing"

func TestParseLocalAVOutput(t *testing.T) {
	if inst, act, name := parseLocalAVOutput(""); inst || act || name == "Windows Defender" {
		t.Fatalf("vazio não pode fingir Windows Defender: inst=%v act=%v name=%q", inst, act, name)
	}
	if inst, act, name := parseLocalAVOutput(`{"installed":true,"active":true,"name":"Kaspersky Endpoint Security"}`); !inst || !act || name != "Kaspersky Endpoint Security" {
		t.Fatalf("Kaspersky inesperado: inst=%v act=%v name=%q", inst, act, name)
	}
	if inst, act, name := parseLocalAVOutput(`{"installed":true,"active":false,"name":"Windows Defender"}`); !inst || act || name != "Windows Defender" {
		t.Fatalf("Defender desativado deveria vir active=false: inst=%v act=%v name=%q", inst, act, name)
	}
}
