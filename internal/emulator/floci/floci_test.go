package floci

import "testing"

func TestEnforcementFromLogs(t *testing.T) {
	cases := map[string]struct {
		log  string
		want bool
	}{
		"enabled single space": {
			log:  "INFO IAM: policy enforcement enabled",
			want: true,
		},
		"enabled column aligned (real floci output)": {
			log:  "2026-12-23 22:20:28,225 INFO  [io.flo.aws.lif.EmulatorLifecycle] IAM:       policy enforcement enabled",
			want: true,
		},
		"disabled": {
			log:  "INFO IAM:       policy enforcement disabled",
			want: false,
		},
		"absent": {
			log:  "INFO starting up\nINFO listening on 0.0.0.0:4566",
			want: false,
		},
		"empty": {
			log:  "",
			want: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := enforcementFromLogs(tc.log); got != tc.want {
				t.Errorf("enforcementFromLogs = %v, want %v", got, tc.want)
			}
		})
	}
}
