package librarycopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// AddLocation writes the coordinates into a video that has none, with ExifTool: only the
// file's metadata changes; picture, sound and the other metadata stay. It reports whether
// the file was changed.
func AddLocation(ctx context.Context, path string, latitude, longitude float64) (bool, error) {
	if latitude < -90 || latitude > 90 || longitude < -180 || longitude > 180 {
		return false, errors.New("coordinates out of range")
	}
	out, err := exec.CommandContext(ctx, "exiftool", "-j", "-n", "-GPSLatitude", "-GPSCoordinates",
		"-LocationInformation", path).Output()
	if err != nil {
		return false, fmt.Errorf("exiftool could not read the file: %w", err)
	}
	var found []map[string]any
	if err := json.Unmarshal(out, &found); err != nil || len(found) != 1 {
		return false, errors.New("unexpected exiftool output")
	}
	for name := range found[0] {
		if name != "SourceFile" {
			return false, nil // It already says where it was taken.
		}
	}
	value := fmt.Sprintf("%.7f %.7f", latitude, longitude)
	// UserData is what Android cameras and Google Photos use, Keys what Apple uses.
	cmd := exec.CommandContext(ctx, "exiftool", "-n", "-overwrite_original",
		"-UserData:GPSCoordinates="+value, "-Keys:GPSCoordinates="+value, path)
	if out, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("exiftool could not write: %s", strings.TrimSpace(string(out)))
	}
	return true, nil
}
