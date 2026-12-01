package setupaws_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gotest.tools/v3/assert"
)

// TestCLI_RefreshCredentials sets up a credential_process profile without
// installing the AWS CLI, then runs that profile's command the way the AWS SDKs
// do (sh -c) and checks it mints a new token and prints working credentials.
func TestCLI_RefreshCredentials(t *testing.T) {
	sts := newFakeSTS(t)
	stubDir, circleciCalls := writeRecordingCircleCI(t)
	s, run := sandbox(t)
	env := map[string]string{
		// No aws on PATH: --install=false must not need it.
		"PATH":                   stubDir + string(os.PathListSeparator) + "/usr/bin:/bin",
		"CIRCLE_JOB":             "terraform plan",
		"CIRCLE_ORGANIZATION_ID": "org-uuid",
		"AWS_DEFAULT_REGION":     "us-east-1",
	}

	out, err := run(t, env, "--install=false", "--refresh-credentials",
		"--role-arn", "arn:aws:iam::123456789012:role/tf-state",
		"--oidc-token-version", "v3", "--audience", "sts.amazonaws.com",
		"--sts-endpoint", sts.URL)
	assert.NilError(t, err, "got: %s", out)
	assert.Assert(t, strings.Contains(out, "setup-aws: assumed arn:aws:sts::123456789012:assumed-role/tf-state/terraform-plan"), "got: %s", out)
	assert.Equal(t, len(sts.requests()), 1, "setup should assume the role once to check it works")

	_, statErr := os.Stat(s.BashEnv)
	assert.Assert(t, os.IsNotExist(statErr), "$BASH_ENV should be untouched, so this works in any shell")

	config, err := os.ReadFile(filepath.Join(s.Home, ".aws", "config"))
	assert.NilError(t, err)
	helper := filepath.Join(s.Home, ".aws", "circleci", "setup-aws")
	wantCmd := "'" + helper + "' --role-arn='arn:aws:iam::123456789012:role/tf-state' --role-session-name='terraform-plan'" +
		" --session-duration=3600 --region='us-east-1' --audience='sts.amazonaws.com' --oidc-token-version=v3" +
		" --sts-endpoint='" + sts.URL + "' --print-credentials"
	assert.Equal(t, string(config), "[default]\ncredential_process = "+wantCmd+"\nregion = us-east-1\n")
	info, err := os.Stat(helper)
	assert.NilError(t, err)
	assert.Equal(t, info.Mode().Perm(), os.FileMode(0o700))

	// What the SDK does when the credentials expire, in a later step: only the
	// job's environment, not the flags, carries over.
	cmd := exec.Command("sh", "-c", wantCmd) //nolint:gosec
	cmd.Env = []string{"PATH=" + env["PATH"], "HOME=" + s.Home}
	stdout, err := cmd.Output()
	assert.NilError(t, err, "stderr: %s", stderrOf(err))

	var creds map[string]any
	assert.NilError(t, json.Unmarshal(stdout, &creds), "stdout must be only the JSON, got: %s", stdout)
	assert.DeepEqual(t, creds, map[string]any{
		"Version":         float64(1),
		"AccessKeyId":     "ASIAFAKE2",
		"SecretAccessKey": "secret2",
		"SessionToken":    "session2",
		"Expiration":      "2030-01-01T00:00:00Z",
	})

	reqs := sts.requests()
	assert.Equal(t, len(reqs), 2)
	for _, r := range reqs {
		assert.Equal(t, r.Get("Action"), "AssumeRoleWithWebIdentity")
		assert.Equal(t, r.Get("RoleArn"), "arn:aws:iam::123456789012:role/tf-state")
		assert.Equal(t, r.Get("RoleSessionName"), "terraform-plan")
	}
	assert.Equal(t, reqs[0].Get("WebIdentityToken"), "token-1")
	assert.Equal(t, reqs[1].Get("WebIdentityToken"), "token-2", "each refresh should mint a new token")

	calls, err := os.ReadFile(circleciCalls)
	assert.NilError(t, err)
	assert.Equal(t, string(calls), strings.Repeat(`run oidc get --claims {"aud":"sts.amazonaws.com"} --v3`+"\n", 2))
}

func TestCLI_RefreshCredentials_InvalidFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"without a role", []string{"--refresh-credentials", "--region", "us-east-1"}, "--refresh-credentials needs --role-arn"},
		{"without a region", []string{"--refresh-credentials", "--role-arn", "arn:aws:iam::123456789012:role/r"}, "--refresh-credentials needs --region"},
		{
			"with a source profile",
			[]string{"--refresh-credentials", "--role-arn", "arn:aws:iam::123456789012:role/r", "--source-profile", "default"},
			"--refresh-credentials and --source-profile can't be used together",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubDir, calls := writeRecordingCircleCI(t)
			_, run := sandbox(t)
			out, err := run(t, map[string]string{
				"PATH":               stubDir + string(os.PathListSeparator) + "/usr/bin:/bin",
				"CIRCLE_JOB":         "build",
				"AWS_DEFAULT_REGION": "",
			}, append([]string{"--install=false"}, tt.args...)...)
			assert.Assert(t, err != nil, "expected an error, got: %s", out)
			assert.Assert(t, strings.Contains(out, tt.want), "got: %s", out)
			_, statErr := os.Stat(calls)
			assert.Assert(t, os.IsNotExist(statErr), "no token should be minted")
		})
	}
}

func TestCLI_RefreshCredentials_WarnsAboutIgnoredFlags(t *testing.T) {
	sts := newFakeSTS(t)
	stubDir, _ := writeRecordingCircleCI(t)
	_, run := sandbox(t)
	out, err := run(t, map[string]string{
		"PATH":                   stubDir + string(os.PathListSeparator) + "/usr/bin:/bin",
		"CIRCLE_JOB":             "build",
		"CIRCLE_ORGANIZATION_ID": "org-uuid",
		"AWS_ACCESS_KEY_ID":      "AKIAFROMENV",
	}, "--install=false", "--refresh-credentials", "--role-arn", "arn:aws:iam::123456789012:role/r",
		"--region", "us-east-1", "--set-aws-env-vars=false", "--sts-endpoint", sts.URL)
	assert.NilError(t, err, "got: %s", out)
	assert.Assert(t, strings.Contains(out, "setup-aws: warning: ignoring --set-aws-env-vars with --refresh-credentials"), "got: %s", out)
	assert.Assert(t, strings.Contains(out, "setup-aws: warning: $AWS_ACCESS_KEY_ID is set"), "got: %s", out)
}

// writeRecordingCircleCI writes a stub circleci that appends its arguments to
// a record file and prints token-N for its Nth call. It returns the stub's
// directory and the record file's path.
func writeRecordingCircleCI(t *testing.T) (dir, record string) {
	t.Helper()
	dir = t.TempDir()
	record = filepath.Join(t.TempDir(), "circleci-calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %[1]s\necho token-$(wc -l < %[1]s | tr -d ' ')\n", record)
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "circleci"), []byte(script), 0o750)) //nolint:gosec
	return dir, record
}

// fakeSTS answers AssumeRoleWithWebIdentity with credentials numbered by call,
// and records each request's form values.
type fakeSTS struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []url.Values
}

func newFakeSTS(t *testing.T) *fakeSTS {
	t.Helper()
	f := &fakeSTS{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "AssumeRoleWithWebIdentity should be unsigned", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, form)
		n := len(f.reqs)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult>
    <Credentials>
      <AccessKeyId>ASIAFAKE%[1]d</AccessKeyId>
      <SecretAccessKey>secret%[1]d</SecretAccessKey>
      <SessionToken>session%[1]d</SessionToken>
      <Expiration>2030-01-01T00:00:00Z</Expiration>
    </Credentials>
    <AssumedRoleUser>
      <Arn>arn:aws:sts::123456789012:assumed-role/tf-state/%[2]s</Arn>
      <AssumedRoleId>AROAFAKE:%[2]s</AssumedRoleId>
    </AssumedRoleUser>
  </AssumeRoleWithWebIdentityResult>
  <ResponseMetadata><RequestId>req-%[1]d</RequestId></ResponseMetadata>
</AssumeRoleWithWebIdentityResponse>`, n, form.Get("RoleSessionName"))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSTS) requests() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.reqs...)
}

// stderrOf returns the stderr a failed exec.Cmd.Output captured.
func stderrOf(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(exitErr.Stderr)
	}
	return ""
}
