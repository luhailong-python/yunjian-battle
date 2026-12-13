package main

import "testing"

func TestValidateProductionConfig(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name:    "dev allows default secret",
			cfg:     Config{Env: "", TokenSecret: defaultDevTokenSecret},
			wantErr: false,
		},
		{
			name:    "production blocks default secret",
			cfg:     Config{Env: "production", TokenSecret: defaultDevTokenSecret},
			wantErr: true,
		},
		{
			name:    "production blocks short secret",
			cfg:     Config{Env: "production", TokenSecret: "too-short-secret-23char"},
			wantErr: true,
		},
		{
			name:    "production accepts strong secret",
			cfg:     Config{Env: "production", TokenSecret: "prod-strong-hmac-secret-0123456789"},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateProductionConfig(tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateProductionConfig(%+v) err=%v, wantErr=%v", tc.cfg, err, tc.wantErr)
			}
		})
	}
}
