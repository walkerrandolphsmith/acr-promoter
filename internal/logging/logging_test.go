package logging

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestText(t *testing.T) {
	var b bytes.Buffer
	log := New(&b, "text", "info").With("image", "team/app:1.0")
	log.Info("copied", "digest", "sha256:abc", "duration", 1234567*time.Microsecond, "note", "two words")
	log.Debug("hidden")
	got := b.String()
	if !strings.Contains(got, "INFO  copied image=team/app:1.0 digest=sha256:abc duration=1.235s note=\"two words\"\n") {
		t.Errorf("text line = %q", got)
	}
	if strings.Contains(got, "hidden") {
		t.Error("debug line written at info level")
	}
}

func TestJSON(t *testing.T) {
	var b bytes.Buffer
	New(&b, "json", "debug").Warn("rejected", "image", "team/app:1.0")
	var m map[string]any
	if err := json.Unmarshal(b.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["msg"] != "rejected" || m["level"] != "WARN" || m["image"] != "team/app:1.0" {
		t.Errorf("json = %v", m)
	}
}

func TestParseLevel(t *testing.T) {
	if ParseLevel("ERROR").String() != "ERROR" || ParseLevel("bogus").String() != "INFO" {
		t.Error("ParseLevel")
	}
}
