package setupaws_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// TestCLI_OIDC_RequiresOrganizationID verifies that an empty
// $CIRCLE_ORGANIZATION_ID fails with a message naming it, rather than minting
// a token with an empty audience.
func TestCLI_OIDC_RequiresOrganizationID(t *testing.T) {
	stubDir := writeStubAWS(t, "2.34.60")
	record := filepath.Join(t.TempDir(), "circleci-calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %s\necho token\n", record)
	assert.NilError(t, os.WriteFile(filepath.Join(stubDir, "circleci"), []byte(script), 0750))
	_, run := sandbox(t)

	out, err := run(t, map[string]string{
		"PATH":                   stubDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AWS_PAGER":              "disabled",
		"CIRCLE_JOB":             "build",
		"CIRCLE_ORGANIZATION_ID": "",
	}, "--configure-credentials", "--role-arn", "arn:aws:iam::123456789012:role/Deploy", "--region", "us-east-1")
	assert.Assert(t, err != nil, "expected an error, got: %s", out)
	assert.Assert(t, strings.Contains(out, "--role-arn needs $CIRCLE_ORGANIZATION_ID, the audience of the CircleCI OIDC token, and it is empty"), "got: %s", out)

	_, statErr := os.Stat(record)
	assert.Assert(t, os.IsNotExist(statErr), "circleci should not be called")
}

// TestCLI_OIDC_RequiresRegion verifies that assuming a role with no region
// anywhere fails with one line naming the fix, before the install check, a
// token is minted or STS is called, rather than with the SDK's "Missing
// Region" endpoint error. It doesn't pass --sts-endpoint, since with one the
// SDK needs no region.
func TestCLI_OIDC_RequiresRegion(t *testing.T) {
	stubDir, circleciCalls := writeRecordingCircleCI(t)
	assert.NilError(t, os.WriteFile(filepath.Join(stubDir, "aws"), []byte("#!/bin/sh\necho 'aws-cli/2.34.60 Python/3.11 Linux/x86_64'\n"), 0o750)) //nolint:gosec
	s, run := sandbox(t)

	out, err := run(t, map[string]string{
		"PATH":                   stubDir + string(os.PathListSeparator) + "/usr/bin:/bin",
		"CIRCLE_JOB":             "build",
		"CIRCLE_ORGANIZATION_ID": "org-uuid",
	}, "--configure-credentials", "--role-arn", "arn:aws:iam::123456789012:role/Deploy")
	assert.Assert(t, err != nil, "expected an error, got: %s", out)
	assert.Equal(t, out, "--role-arn needs a region to call STS, and none is set: pass --region, or set $AWS_REGION or $AWS_DEFAULT_REGION\n")

	_, statErr := os.Stat(circleciCalls)
	assert.Assert(t, os.IsNotExist(statErr), "no token should be minted")
	_, statErr = os.Stat(s.BashEnv)
	assert.Assert(t, os.IsNotExist(statErr), "$BASH_ENV should be untouched")
}

// TestCLI_OIDC_RegionSources verifies the role is assumed with the region from
// each place the AWS SDK reads one, not only --region.
func TestCLI_OIDC_RegionSources(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		args   []string
		config string
	}{
		{name: "--region", args: []string{"--region", "us-east-1"}},
		{name: "$AWS_REGION", env: map[string]string{"AWS_REGION": "us-east-1"}},
		{name: "$AWS_DEFAULT_REGION", env: map[string]string{"AWS_DEFAULT_REGION": "us-east-1"}},
		{name: "shared config", config: "[default]\nregion = us-east-1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sts := newFakeSTS(t)
			stubDir, _ := writeRecordingCircleCI(t)
			awsDir, _ := writeRecordingAWS(t, "2.34.60")
			s, run := sandbox(t)
			if tt.config != "" {
				assert.NilError(t, os.MkdirAll(filepath.Join(s.Home, ".aws"), 0o700))
				assert.NilError(t, os.WriteFile(filepath.Join(s.Home, ".aws", "config"), []byte(tt.config), 0o600))
			}
			env := map[string]string{
				"PATH":                   stubDir + string(os.PathListSeparator) + awsDir + string(os.PathListSeparator) + "/usr/bin:/bin",
				"CIRCLE_JOB":             "build",
				"CIRCLE_ORGANIZATION_ID": "org-uuid",
			}
			maps.Copy(env, tt.env)

			out, err := run(t, env, append([]string{"--install=false", "--configure-credentials",
				"--role-arn", "arn:aws:iam::123456789012:role/Deploy", "--sts-endpoint", sts.URL}, tt.args...)...)
			assert.NilError(t, err, "got: %s", out)
			assert.Equal(t, len(sts.requests()), 1)

			bashEnv, err := os.ReadFile(s.BashEnv)
			assert.NilError(t, err)
			assert.Assert(t, strings.Contains(string(bashEnv), "export AWS_ACCESS_KEY_ID='ASIAFAKE1'"), "got: %s", bashEnv)
		})
	}
}
