package card

import (
	"slices"
	"testing"
)

// TAGS (CARD-CONTRACT "Trial isolation") are key=value pairs the referee
// reads as NOVA_SPRINT_TAG_<key>; a bad pair or a key given twice is no tags.
func TestTags(t *testing.T) {
	t.Parallel()
	got, ok := Tags("tier: pro\nPATHS: a\nTAGS: lang=go, slot=3\n\nprose\nTAGS: x=y")
	if !ok || !slices.Equal(got, [][2]string{{"lang", "go"}, {"slot", "3"}}) {
		t.Fatalf("Tags = %q %v", got, ok)
	}
	for _, bad := range []string{"TAGS: lang", "TAGS: lang=go lang=rs", "TAGS: 1x=y", "TAGS: k=a/b", "TAGS: k=$(x)"} {
		if _, ok := Tags("tier: pro\n" + bad); ok {
			t.Errorf("%q read as tags", bad)
		}
	}
	if got, ok := Tags("tier: pro\nPATHS: a"); !ok || got != nil {
		t.Fatalf("no TAGS: %q %v", got, ok)
	}
}
