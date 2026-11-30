package platform

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMacDiskImageSnapshotPreservesOtherVolumesAndUnknowns(t *testing.T) {
	mount := t.TempDir()
	data, err := json.Marshal(map[string]any{"images": []any{map[string]any{"system-entities": []any{map[string]string{"mount-point": mount}}}}})
	if err != nil {
		t.Fatal(err)
	}
	probe := macDiskImageProbeFromJSON(data)
	for path, wantImage := range map[string]bool{
		filepath.Join(mount, "Installer.app"): true,
		mount + "-external":                   false,
		filepath.Join(t.TempDir(), "App.app"): false,
	} {
		if image, known := probe(path); !known || image != wantImage {
			t.Fatalf("%s: image=%v known=%v", path, image, known)
		}
	}
	alias := filepath.Join(t.TempDir(), "image-alias")
	if err := os.Symlink(mount, alias); err == nil {
		if image, known := probe(alias); !known || !image {
			t.Fatal("image alias bypassed volume classification")
		}
	}
	for _, invalid := range []string{"broken", `{}`, `{"images":null}`, `{"images":[{}]}`, `{"images":[{"system-entities":[{"mount-point":"relative"}]}]}`} {
		if image, known := macDiskImageProbeFromJSON([]byte(invalid))(mount); known || image {
			t.Fatalf("malformed image metadata granted exclusion: %s", invalid)
		}
	}
	if image, known := macDiskImageProbeFromJSON([]byte(`{"images":[]}`))(mount); !known || image {
		t.Fatal("empty image inventory rejected ordinary installations")
	}
}
