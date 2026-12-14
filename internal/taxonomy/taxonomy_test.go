package taxonomy

import (
	"reflect"
	"testing"
)

func TestNormalizeSceneTag(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", "default"},
		{"window_outdoor", "balcony"},
		{"window-outdoor", "balcony"},
		{"窗边", "balcony"},
		{"dining", "kitchen"},
		{"living_room", "sofa"},
		{"wake_up", "bed"},
		{"study", "desk"},
		{"try_on", "mirror"},
		{"打游戏", "gaming"},
		{"housework", "chores"},
		{"custom-room", "custom_room"},
	}
	for _, tc := range cases {
		if got := NormalizeSceneTag(tc.raw); got != tc.want {
			t.Errorf("NormalizeSceneTag(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := NormalizeSceneTag("", ""); got != "" {
		t.Errorf("NormalizeSceneTag('', '') = %q, want ''", got)
	}
}

func TestSceneFallbackChain(t *testing.T) {
	if got := SceneFallbackChain("gaming"); !reflect.DeepEqual(got, []string{"gaming", "desk", "sofa", "default"}) {
		t.Errorf("gaming chain = %v", got)
	}
	if got := SceneFallbackChain("window"); !reflect.DeepEqual(got, []string{"balcony", "sofa", "default"}) {
		t.Errorf("window chain = %v", got)
	}
	if got := SceneFallbackChain("rooftop"); !reflect.DeepEqual(got, []string{"rooftop", "sofa", "default"}) {
		t.Errorf("unknown chain = %v", got)
	}
}

func TestInferSceneTag(t *testing.T) {
	if got := InferSceneTag("default", "home/day/coat/balcony_sun.png"); got != "balcony" {
		t.Errorf("got %q, want balcony", got)
	}
	if got := InferSceneTag("default", "home/day/coat/photo.png", "在厨房煮夜宵"); got != "kitchen" {
		t.Errorf("got %q, want kitchen", got)
	}
	if got := InferSceneTag("default", "home/day/coat/unknown.png"); got != "default" {
		t.Errorf("got %q, want default", got)
	}
}
