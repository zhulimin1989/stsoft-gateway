package buildinfo

import "testing"

const validBuildSHA = "0123456789abcdef0123456789abcdef01234567"

func TestProducerBuildSHA(t *testing.T) {
	original := CommitSHA
	t.Cleanup(func() { CommitSHA = original })

	tests := []struct {
		name string
		sha  string
		want string
	}{
		{"canonical", validBuildSHA, validBuildSHA},
		{"development", "development", ""},
		{"short", "0123456", ""},
		{"uppercase", "0123456789ABCDEF0123456789ABCDEF01234567", ""},
		{"padded", " " + validBuildSHA + " ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			CommitSHA = tt.sha
			if got := ProducerBuildSHA(); got != tt.want {
				t.Fatalf("ProducerBuildSHA()=%q want %q", got, tt.want)
			}
		})
	}
}

func TestValidateForEnvironment(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		sha     string
		allow   bool
		wantErr bool
	}{
		{"production valid", "production", validBuildSHA, false, false},
		{"production development", "production", "development", false, true},
		{"production bypass rejected", "production", "development", true, true},
		{"prod empty", "prod", "", false, true},
		{"region production bypass rejected", "prod-aws-us-east-1", "development", true, true},
		{"region uat bypass rejected", "uat-aws-hongkong", "development", true, true},
		{"region test bypass rejected", "test-aws-cn", "development", true, true},
		{"staging invalid", "staging", "development", false, true},
		{"unknown invalid", "", "development", true, true},
		{"test without bypass", "test", "development", false, true},
		{"test with bypass", "test", "development", true, false},
		{"ci with bypass", "ci", "", true, false},
		{"uppercase invalid", "production", "0123456789ABCDEF0123456789ABCDEF01234567", false, true},
		{"padded invalid", "production", " " + validBuildSHA + " ", false, true},
		{"dev without bypass", "dev", "", false, true},
		{"dev with bypass", "dev", "", true, false},
		{"development with bypass", "development", "development", true, false},
		{"local with bypass", "local", "0123456", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateForEnvironment(tt.env, tt.sha, tt.allow); (err != nil) != tt.wantErr {
				t.Fatalf(
					"ValidateForEnvironment(%q,%q,%v) err=%v wantErr=%v",
					tt.env,
					tt.sha,
					tt.allow,
					err,
					tt.wantErr,
				)
			}
		})
	}
}
