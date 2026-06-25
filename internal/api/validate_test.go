package api

import "testing"

func TestDecodeStrict(t *testing.T) {
	type credit struct {
		Amount int64  `json:"amount"`
		Reason string `json:"reason"`
	}
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"valid", `{"amount":100,"reason":"battle"}`, false},
		{"unknown field", `{"amount":100,"reason":"b","x":1}`, true},
		{"trailing data", `{"amount":100,"reason":"b"}{}`, true},
		{"float into int", `{"amount":1.5,"reason":"b"}`, true},
		{"overflow int64", `{"amount":99999999999999999999999,"reason":"b"}`, true},
		{"garbage", `not json`, true},
		{"empty", ``, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var c credit
			err := decodeStrict([]byte(tc.input), &c)
			if (err != nil) != tc.wantErr {
				t.Fatalf("decodeStrict(%q) err=%v, wantErr=%v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestValidateAmount(t *testing.T) {
	cases := []struct {
		v       int64
		wantErr bool
	}{
		{1, false},
		{maxAmount, false},
		{0, true},
		{-5, true},
		{maxAmount + 1, true},
	}
	for _, tc := range cases {
		if err := validateAmount("amount", tc.v); (err != nil) != tc.wantErr {
			t.Errorf("validateAmount(%d) err=%v wantErr=%v", tc.v, err, tc.wantErr)
		}
	}
}

func TestValidateID(t *testing.T) {
	cases := []struct {
		v       string
		wantErr bool
	}{
		{"player-1", false},
		{"a.b:c_d", false},
		{"", true},
		{"has space", true},
		{"emoji😀", true},
	}
	for _, tc := range cases {
		if err := validateID("playerId", tc.v, maxPlayerLen); (err != nil) != tc.wantErr {
			t.Errorf("validateID(%q) err=%v wantErr=%v", tc.v, err, tc.wantErr)
		}
	}
}

func TestValidateKey(t *testing.T) {
	if err := validateKey(""); err == nil {
		t.Error("empty key should be rejected")
	}
	if err := validateKey("abc-123"); err != nil {
		t.Errorf("valid key rejected: %v", err)
	}
}
