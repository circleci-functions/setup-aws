package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/circleci-functions/setup-aws/awsconfigure"
	"github.com/circleci-functions/setup-aws/awsoidc"
)

// validateRefresh checks the flags --refresh-credentials needs, which are also
// what the profile it writes passes to --print-credentials.
func (c *cli) validateRefresh() error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("--refresh-credentials isn't supported on Windows yet")
	}
	if c.RoleARN == "" {
		return fmt.Errorf("--refresh-credentials needs --role-arn")
	}
	if c.RoleSessionName == "" {
		return fmt.Errorf("--role-session-name is required when --role-arn is set")
	}
	if c.Region == "" {
		return fmt.Errorf("--refresh-credentials needs --region (or $AWS_DEFAULT_REGION), for STS and the profile")
	}
	return nil
}

// setupRefreshingCredentials assumes the role once, so a role or trust policy
// that doesn't work fails this step rather than the first AWS call, then
// writes a profile whose credential_process runs a copy of this binary with
// --print-credentials. The AWS SDKs run it again whenever the credentials it
// printed expire, so each refresh gets a new OIDC token.
func (c *cli) setupRefreshingCredentials(ctx context.Context) error {
	creds, err := c.assumeRole(ctx)
	if err != nil {
		return err
	}

	helper, err := installCredentialHelper()
	if err != nil {
		return fmt.Errorf("copy setup-aws for credential_process: %w", err)
	}
	if err := awsconfigure.ConfigureCredentialProcess(c.ProfileName, c.credentialProcessCommand(helper), c.Region); err != nil {
		return err
	}

	warnEnvOverrides(os.Stderr, c.ProfileName)
	fmt.Fprintf(os.Stderr, "setup-aws: assumed %s; the AWS %s profile runs setup-aws for new credentials when these expire at %s\n",
		creds.AssumedRoleARN, c.ProfileName, creds.Expiration.UTC().Format(time.RFC3339))
	return nil
}

// credentialProcessCommand is the profile's credential_process: helper run
// with the flags this run resolved. The SDKs run it with sh -c, so each value
// is single-quoted. It ends with an unquoted flag, as the Go SDK strips a
// value's quotes when it both starts and ends with one.
func (c *cli) credentialProcessCommand(helper string) string {
	audience, _ := c.audience() // already resolved by assumeRole
	args := []string{
		shellQuote(helper),
		"--role-arn=" + shellQuote(c.RoleARN),
		"--role-session-name=" + shellQuote(awsoidc.SanitizeSessionName(c.RoleSessionName)),
		"--session-duration=" + strconv.Itoa(c.SessionDuration),
		"--region=" + shellQuote(c.Region),
		"--audience=" + shellQuote(audience),
		"--oidc-token-version=" + c.TokenVersion,
	}
	if c.STSEndpoint != "" {
		args = append(args, "--sts-endpoint="+shellQuote(c.STSEndpoint))
	}
	return strings.Join(append(args, "--print-credentials"), " ")
}

// processCredentials is the credential_process output format.
type processCredentials struct {
	Version         int    `json:"Version"`
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	SessionToken    string `json:"SessionToken"`
	Expiration      string `json:"Expiration"`
}

// printCredentials mints a new OIDC token, assumes the role and writes the
// credentials to w as credential_process JSON. Nothing else goes to w, since
// the SDK parses all of it.
func (c *cli) printCredentials(ctx context.Context, w io.Writer) error {
	creds, err := c.assumeRole(ctx)
	if err != nil {
		return err
	}
	// Printing the credentials is the point: the SDK reads them from stdout.
	return json.NewEncoder(w).Encode(processCredentials{ //nolint:gosec
		Version:         1,
		AccessKeyID:     creds.AccessKeyID,
		SecretAccessKey: creds.SecretAccessKey,
		SessionToken:    creds.SessionToken,
		Expiration:      creds.Expiration.UTC().Format(time.RFC3339),
	})
}

// installCredentialHelper copies the running binary to ~/.aws/circleci, where
// it stays for the rest of the job. The agent's copy is in a temp directory
// whose layout isn't promised. The copy is renamed into place, so a later run
// doesn't change the file under a refresh that's running it.
func installCredentialHelper() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".aws", "circleci")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, "setup-aws")

	src, err := os.Open(self) //nolint:gosec
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(dir, ".setup-aws-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o700); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return "", err
	}
	return dest, nil
}

// warnEnvOverrides warns about env vars the AWS SDKs use ahead of the profile,
// so the credentials it refreshes would not be the ones used.
func warnEnvOverrides(w io.Writer, profile string) {
	for _, v := range []string{"AWS_ACCESS_KEY_ID", "AWS_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
		if os.Getenv(v) != "" {
			fmt.Fprintf(w, "setup-aws: warning: $%s is set, and the AWS SDKs use it ahead of the %s profile; unset it in later steps\n", v, profile)
		}
	}
	if p := os.Getenv("AWS_PROFILE"); p != "" && p != profile {
		fmt.Fprintf(w, "setup-aws: warning: $AWS_PROFILE is %s, so the AWS SDKs won't use the %s profile unless later steps change it\n", p, profile)
	} else if p == "" && profile != "default" {
		fmt.Fprintf(w, "setup-aws: set AWS_PROFILE=%s in later steps to use these credentials\n", profile)
	}
}
