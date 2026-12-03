package api

import (
	"encoding/json"
	"testing"
)

func TestNativeJSONValueHelpers(t *testing.T) {
	if value, err := nativeStringValue(json.RawMessage(`"  hello  "`), "name"); err != nil || value != "hello" {
		t.Fatalf("string value = %q %v", value, err)
	}
	if value, err := nativeIntValue(json.RawMessage(`7`), "count"); err != nil || value != 7 {
		t.Fatalf("int value = %d %v", value, err)
	}
	if value, err := nativeInt64Value(json.RawMessage(`8`), "ticks"); err != nil || value != 8 {
		t.Fatalf("int64 value = %d %v", value, err)
	}
	if value, err := nativeFloatValue(json.RawMessage(`1.5`), "score"); err != nil || value != 1.5 {
		t.Fatalf("float value = %f %v", value, err)
	}
	if value, err := nativeBoolValue(json.RawMessage(`true`), "played"); err != nil || !value {
		t.Fatalf("bool value = %v %v", value, err)
	}
	for _, raw := range []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`"bad"`)} {
		if _, err := nativeIntValue(raw, "count"); err == nil {
			t.Fatalf("int value accepted %s", raw)
		}
	}
	if _, err := nativeStringValue(json.RawMessage(`null`), "name"); err == nil {
		t.Fatal("string value accepted null")
	}
	if _, err := nativeInt64Value(json.RawMessage(`"bad"`), "ticks"); err == nil {
		t.Fatal("int64 value accepted a string")
	}
	if _, err := nativeFloatValue(json.RawMessage(`null`), "score"); err == nil {
		t.Fatal("float value accepted null")
	}
	if _, err := nativeBoolValue(json.RawMessage(`1`), "played"); err == nil {
		t.Fatal("bool value accepted a number")
	}
}
