package docker

import "testing"

func TestParseFolderCheckComparesDevices(t *testing.T) {
	got, err := parseFolderCheck("labserver\n2049\n2049\n64768\n1234567\n")
	if err != nil {
		t.Fatalf("parseFolderCheck: %v", err)
	}
	if got.Host != "labserver" || got.Free != 1234567 || !got.OnRoot || got.SameAsDisks {
		t.Errorf("got %+v", got)
	}
	if _, err := parseFolderCheck("bad host!\n1\n2\n3\n4\n"); err == nil {
		t.Errorf("a host name with unsafe characters was accepted")
	}
}

func TestParseBackupResult(t *testing.T) {
	got, err := parseBackupResult("labserver abc123 1000 5000\n")
	if err != nil {
		t.Fatalf("parseBackupResult: %v", err)
	}
	if got.Host != "labserver" || got.SHA256 != "abc123" || got.Size != 1000 || got.Unpacked != 5000 {
		t.Errorf("got %+v", got)
	}
	if _, err := parseBackupResult("labserver abc123 x 5000"); err == nil {
		t.Errorf("a non-numeric size was accepted")
	}
}

func TestParseBackupFilesSplitsKinds(t *testing.T) {
	got := parseBackupFiles("H labserver\nD 2049 2049\nA DEB01_2026-12-06_020000\nN {\"name\":\"DEB01_2026-12-06_020000\"}\n\n")
	if got.Host != "labserver" || !got.OnRoot || len(got.Archives) != 1 || len(got.Notes) != 1 {
		t.Errorf("got %+v", got)
	}
}
