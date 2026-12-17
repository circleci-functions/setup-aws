// Package awsoidc handles OIDC-based role assumption for AWS.
package awsoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Credentials holds temporary AWS credentials returned by AssumeRole.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	// Expiration is when the credentials stop working.
	Expiration time.Time
	// AssumedRoleARN names the session, e.g.
	// arn:aws:sts::123456789012:assumed-role/Deploy/build.
	AssumedRoleARN string
}

// AssumeRoleOptions controls the STS AssumeRoleWithWebIdentity call.
type AssumeRoleOptions struct {
	RoleARN          string
	RoleSessionName  string
	WebIdentityToken string
	DurationSeconds  int32
	Region           string
	// IgnoreSharedConfig leaves ~/.aws/config, ~/.aws/credentials and the
	// AWS_* environment unread, for when they point at a profile that runs
	// this code to get credentials.
	IgnoreSharedConfig bool
	// Endpoint overrides the STS endpoint. Used by tests.
	Endpoint string
}

// SanitizeSessionName replaces any character not in the ASCII set
// [A-Za-z0-9=,.@_-] with a hyphen and truncates to 64 characters,
// matching AWS STS session name requirements.
func SanitizeSessionName(name string) string {
	runes := []rune(name)
	for i, r := range runes {
		if !isAllowedSessionRune(r) {
			runes[i] = '-'
		}
	}
	if len(runes) > 64 {
		runes = runes[:64]
	}
	return string(runes)
}

func isAllowedSessionRune(r rune) bool {
	return (r >= 'A' && r <= 'Z') ||
		(r >= 'a' && r <= 'z') ||
		(r >= '0' && r <= '9') ||
		strings.ContainsRune("=,.@_-", r)
}

// TokenOptions selects the CircleCI OIDC token GetOIDCToken mints.
type TokenOptions struct {
	// Audience is the token's aud claim.
	Audience string
	// V3 mints a V3 token, whose sub claim names the checkout and config
	// sources, instead of a V2 one.
	V3 bool
}

// GetOIDCToken mints a CircleCI OIDC token via `circleci run oidc get`.
// It retries up to 3 times with a 1-second delay between attempts, unless the
// circleci CLI is missing, which retrying can't fix.
func GetOIDCToken(ctx context.Context, opts TokenOptions) (string, error) {
	claims, err := json.Marshal(map[string]string{"aud": opts.Audience})
	if err != nil {
		return "", err
	}
	args := []string{"run", "oidc", "get", "--claims", string(claims)}
	if opts.V3 {
		args = append(args, "--v3")
	}
	var lastErr error
	for i := range 3 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Second):
			}
		}
		out, err := exec.CommandContext(ctx, "circleci", args...).Output() //nolint:gosec
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("get OIDC token: the circleci CLI is needed to mint the token and isn't on PATH: %w", err)
		}
		if err != nil {
			lastErr = withStderr(err)
			continue
		}
		if token := strings.TrimSpace(string(out)); token != "" {
			return token, nil
		}
		lastErr = fmt.Errorf("empty token returned")
	}
	return "", fmt.Errorf("get OIDC token after 3 attempts: %w", lastErr)
}

// withStderr adds a failed command's stderr to err, since exec only reports
// the exit status and the reason is usually in stderr.
func withStderr(err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return fmt.Errorf("%w: %s", err, stderr)
		}
	}
	return err
}

// stsClient is the subset of sts.Client used by assumeRole. Defined as an
// interface so tests can inject a fake.
type stsClient interface {
	AssumeRoleWithWebIdentity(context.Context, *sts.AssumeRoleWithWebIdentityInput, ...func(*sts.Options)) (*sts.AssumeRoleWithWebIdentityOutput, error)
}

// AssumeRole calls STS AssumeRoleWithWebIdentity and returns temporary credentials.
func AssumeRole(ctx context.Context, opts AssumeRoleOptions) (Credentials, error) {
	// AssumeRoleWithWebIdentity is unsigned, so no credentials are looked
	// for: one could be a profile whose credential_process runs setup-aws.
	if opts.IgnoreSharedConfig {
		client := sts.New(sts.Options{ //nolint:exhaustruct
			Region:       opts.Region,
			Credentials:  aws.AnonymousCredentials{},
			BaseEndpoint: nilIfEmpty(opts.Endpoint),
		})
		return assumeRole(ctx, client, opts)
	}
	cfg, err := loadConfig(ctx, opts.Region)
	if err != nil {
		return Credentials{}, err
	}
	return assumeRole(ctx, sts.NewFromConfig(cfg, func(o *sts.Options) {
		if opts.Endpoint != "" {
			o.BaseEndpoint = &opts.Endpoint
		}
	}), opts)
}

// Region returns the region AssumeRole calls STS in when it reads the shared
// config: region if set, or else the one the AWS SDK resolves from
// $AWS_REGION, $AWS_DEFAULT_REGION or the shared config. It's empty when none
// is set, so callers can fail with a clear message rather than the SDK's
// endpoint resolution error.
func Region(ctx context.Context, region string) (string, error) {
	cfg, err := loadConfig(ctx, region)
	if err != nil {
		return "", err
	}
	return cfg.Region, nil
}

func loadConfig(ctx context.Context, region string) (aws.Config, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(aws.AnonymousCredentials{}),
	)
	if err != nil {
		return aws.Config{}, fmt.Errorf("load AWS config: %w", err)
	}
	return cfg, nil
}

func assumeRole(ctx context.Context, client stsClient, opts AssumeRoleOptions) (Credentials, error) {
	duration := opts.DurationSeconds
	resp, err := client.AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          &opts.RoleARN,
		RoleSessionName:  &opts.RoleSessionName,
		WebIdentityToken: &opts.WebIdentityToken,
		DurationSeconds:  &duration,
	})
	if err != nil {
		return Credentials{}, fmt.Errorf("assume role with web identity: %w", err)
	}
	creds := resp.Credentials
	if creds == nil {
		return Credentials{}, fmt.Errorf("STS returned empty credentials")
	}
	out := Credentials{
		AccessKeyID:     toString(creds.AccessKeyId),
		SecretAccessKey: toString(creds.SecretAccessKey),
		SessionToken:    toString(creds.SessionToken),
	}
	if creds.Expiration != nil {
		out.Expiration = *creds.Expiration
	}
	if resp.AssumedRoleUser != nil {
		out.AssumedRoleARN = toString(resp.AssumedRoleUser.Arn)
	}
	return out, nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func toString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
