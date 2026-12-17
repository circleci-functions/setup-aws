// Command setup-aws installs the AWS CLI v2 and, when --configure-credentials
// is set, configures AWS credentials (static access key or OIDC-based role
// assumption) in ~/.aws/credentials and ~/.aws/config, exporting environment
// variables to $BASH_ENV. With --refresh-credentials it instead writes a
// profile whose credential_process runs setup-aws again whenever the AWS SDK
// needs new credentials.
//
// Supported platforms: linux, linux/alpine, darwin.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/circleci-functions/toolkit/functionyaml"
	"github.com/circleci-functions/toolkit/sdk"

	"github.com/circleci-functions/setup-aws/awsconfigure"
	"github.com/circleci-functions/setup-aws/awsinstall"
	"github.com/circleci-functions/setup-aws/awsoidc"
)

type cli struct {
	// install options
	Install           bool   `name:"install" help:"Install the AWS CLI. Pass --install=false when only credentials are needed, e.g. for Terraform; other modes than --refresh-credentials still run aws configure set when --region is set." default:"true" negatable:""`
	Version           string `help:"AWS CLI version to install (e.g. 2.13.0, latest)." default:"latest" example:"2.13.0"`
	OverrideInstalled bool   `name:"override-installed" help:"Force reinstall even if already installed."`
	EnableAWSPager    bool   `name:"enable-aws-pager" help:"Leave the AWS CLI output pager on instead of disabling it for later steps."`
	InstallDir        string `name:"install-dir" help:"Installation directory for the AWS CLI. Used by the Linux installer only." default:"/usr/local/aws-cli"`
	BinaryDir         string `name:"binary-dir" help:"Directory for the aws binary symlink. Used by the Linux installer only." default:"/usr/local/bin"`
	UseBrew           bool   `name:"use-brew" help:"Install via Homebrew (macOS only). Homebrew installs its current version and ignores --version."`
	// hidden override for tests
	BaseURL string `name:"base-url" help:"Override download base URL." hidden:""`

	// ConfigureCredentials gates all credential and region configuration below.
	// When false, setup-aws only installs the AWS CLI.
	ConfigureCredentials bool `name:"configure-credentials" help:"Configure AWS credentials after installing the CLI."`

	// credential options (used when --configure-credentials is set)
	ProfileName            string `name:"profile-name" help:"AWS credentials profile to configure." default:"default"`
	AWSAccessKeyID         string `name:"aws-access-key-id" help:"AWS access key ID." env:"AWS_ACCESS_KEY_ID"`
	AWSSecretAccessKey     string `name:"aws-secret-access-key" help:"AWS secret access key." env:"AWS_SECRET_ACCESS_KEY"`
	Region                 string `name:"region" help:"AWS region." env:"AWS_DEFAULT_REGION"`
	ConfigureDefaultRegion bool   `name:"configure-default-region" help:"Set the default region in ~/.aws/config." default:"true"`
	ConfigureProfileRegion bool   `name:"configure-profile-region" help:"Set the region for the named profile." default:"true"`

	// OIDC role assumption (used when --configure-credentials is set)
	RoleARN         string `name:"role-arn" help:"Role ARN to assume via OIDC, or to write to the profile with --source-profile."`
	RoleSessionName string `name:"role-session-name" help:"Session name for the assumed role." env:"CIRCLE_JOB"`
	SessionDuration int    `name:"session-duration" help:"Session duration in seconds." default:"3600"`
	SetAWSEnvVars   bool   `name:"set-aws-env-vars" help:"Export assumed-role credentials to $BASH_ENV." default:"true"`
	TokenVersion    string `name:"oidc-token-version" help:"Version of the CircleCI OIDC token to exchange for the role: v2, or v3, whose sub claim names the checkout and config sources." enum:"v2,v3" default:"v2"`
	Audience        string `name:"audience" help:"Audience (aud claim) of the CircleCI OIDC token. Defaults to $CIRCLE_ORGANIZATION_ID; AWS recommends sts.amazonaws.com."`

	// RefreshCredentials writes a credential_process profile instead of
	// exporting one set of credentials.
	RefreshCredentials bool `name:"refresh-credentials" help:"Rather than exporting credentials that expire with the session, write a profile whose credential_process runs setup-aws to mint a new OIDC token and assume --role-arn whenever the AWS SDK needs credentials, so jobs longer than the session keep working. Works in any shell. Implies --configure-credentials."`
	// PrintCredentials is what that profile runs: mint, assume, and print
	// the credentials as credential_process JSON.
	PrintCredentials bool `name:"print-credentials" hidden:""`
	// STSEndpoint overrides the STS endpoint, for tests.
	STSEndpoint string `name:"sts-endpoint" hidden:""`

	// Profile-based role assumption (used when --configure-credentials is set).
	// Setting --source-profile selects this mode: rather than assuming the role
	// via OIDC, --role-arn, --source-profile and --region are written to the
	// named profile so the AWS CLI assumes the role itself on each call.
	SourceProfile string `name:"source-profile" help:"Source profile for --role-arn. Setting this writes role_arn/source_profile/region to the profile instead of assuming the role via OIDC."`
}

// Validate checks flag combinations. Kong runs it before Run, so a bad
// combination fails before anything is installed or written.
func (c *cli) Validate(kctx *kong.Context) error {
	if c.PrintCredentials {
		return c.validateRefresh()
	}
	if c.RefreshCredentials {
		c.ConfigureCredentials = true
	}
	c.warnIgnoredFlags(passedFlags(kctx))
	if !c.ConfigureCredentials {
		return nil
	}
	if c.RefreshCredentials {
		if c.SourceProfile != "" {
			return fmt.Errorf("--refresh-credentials and --source-profile can't be used together")
		}
		return c.validateRefresh()
	}
	if c.SourceProfile != "" {
		if c.RoleARN == "" {
			return fmt.Errorf("--role-arn is required when --source-profile is set")
		}
		return nil
	}
	if c.RoleARN != "" && c.RoleSessionName == "" {
		return fmt.Errorf("--role-session-name is required when --role-arn is set")
	}
	if c.RoleARN == "" {
		return c.validateStaticKeys()
	}
	return nil
}

// validateStaticKeys checks both halves of a static access key are set, since
// the AWS CLI treats a profile with empty keys as a credential source and
// would fail every call with InvalidClientTokenId.
func (c *cli) validateStaticKeys() error {
	var missing []string
	if c.AWSAccessKeyID == "" {
		missing = append(missing, "set $AWS_ACCESS_KEY_ID or pass --aws-access-key-id")
	}
	if c.AWSSecretAccessKey == "" {
		missing = append(missing, "set $AWS_SECRET_ACCESS_KEY or pass --aws-secret-access-key")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("--configure-credentials needs an access key when --role-arn isn't set: %s", strings.Join(missing, "; "))
}

func (c *cli) Run(ctx context.Context, client *sdk.Client) error {
	if c.PrintCredentials {
		return c.printCredentials(ctx, os.Stdout)
	}
	if err := c.checkRegion(ctx); err != nil {
		return err
	}
	var res result
	if c.Install {
		if err := c.install(ctx); err != nil {
			return err
		}
	}

	if c.ConfigureCredentials {
		res.Region = c.Region
		res.AccountID = accountID(c.RoleARN)
		if c.RefreshCredentials {
			if err := c.setupRefreshingCredentials(ctx); err != nil {
				return err
			}
		} else {
			creds, err := c.configureCredentials(ctx)
			if err != nil {
				return err
			}
			res.Credentials = creds
		}
	}
	res.Version, _ = awsinstall.InstalledVersion(ctx)
	return setOutputs(ctx, client, res)
}

// checkRegion fails when a role is to be assumed via OIDC and no region
// resolves, before anything is installed or a token minted, since STS can't
// be called without one. It's checked here rather than in Validate because
// the region can come from the shared config, and so that the error isn't
// buried under the usage text Kong prints for flag errors.
func (c *cli) checkRegion(ctx context.Context) error {
	if !c.ConfigureCredentials || c.RoleARN == "" || c.SourceProfile != "" || c.RefreshCredentials {
		return nil
	}
	region, err := awsoidc.Region(ctx, c.Region)
	if err != nil {
		return err
	}
	if region == "" {
		return fmt.Errorf("--role-arn needs a region to call STS, and none is set: pass --region, or set $AWS_REGION or $AWS_DEFAULT_REGION")
	}
	return nil
}

// install installs the AWS CLI and turns its pager off for later steps.
func (c *cli) install(ctx context.Context) error {
	if err := awsinstall.Ensure(ctx, awsinstall.EnsureOptions{
		Version:           c.Version,
		OverrideInstalled: c.OverrideInstalled,
		InstallDir:        c.InstallDir,
		BinaryDir:         c.BinaryDir,
		UseBrew:           c.UseBrew,
		BaseURL:           c.BaseURL,
	}); err != nil {
		return err
	}

	if !c.EnableAWSPager && os.Getenv("AWS_PAGER") == "" {
		if err := disableAWSPager(); err != nil {
			return fmt.Errorf("disable aws pager: %w", err)
		}
	}
	return nil
}

// configureCredentials configures the profile. It returns the assumed-role
// credentials when it assumed a role via OIDC, and nil otherwise.
func (c *cli) configureCredentials(ctx context.Context) (*awsoidc.Credentials, error) {
	// Profile-based role assumption: write role_arn/source_profile to the named
	// profile so the AWS CLI assumes the role itself, rather than assuming it
	// here via OIDC.
	if c.SourceProfile != "" {
		if err := awsconfigure.ConfigureRoleARN(ctx, c.ProfileName, c.RoleARN, c.SourceProfile); err != nil {
			return nil, err
		}
		return nil, awsconfigure.ConfigureRegion(ctx, c.ProfileName, c.Region, c.ConfigureDefaultRegion, c.ConfigureProfileRegion)
	}

	// Resolve the credentials to use for configuration. Static key/secret are
	// the default; OIDC role assumption overrides all three when role-arn is set.
	accessKeyID := c.AWSAccessKeyID
	secretAccessKey := c.AWSSecretAccessKey
	var sessionToken string
	var assumed *awsoidc.Credentials

	if c.RoleARN != "" {
		creds, err := c.assumeRole(ctx)
		if err != nil {
			return nil, err
		}
		assumed = &creds
		accessKeyID = creds.AccessKeyID
		secretAccessKey = creds.SecretAccessKey
		sessionToken = creds.SessionToken
		if c.SetAWSEnvVars {
			if err := exportCredsToEnv(creds); err != nil {
				return nil, fmt.Errorf("export credentials to BASH_ENV: %w", err)
			}
		}
	}

	err := awsconfigure.Configure(ctx, awsconfigure.Options{
		Profile:                c.ProfileName,
		AccessKeyID:            accessKeyID,
		SecretAccessKey:        secretAccessKey,
		SessionToken:           sessionToken,
		Region:                 c.Region,
		ConfigureDefaultRegion: c.ConfigureDefaultRegion,
		ConfigureProfileRegion: c.ConfigureProfileRegion,
	})
	if err != nil {
		return nil, err
	}
	return assumed, nil
}

func (c *cli) assumeRole(ctx context.Context) (awsoidc.Credentials, error) {
	audience, err := c.audience()
	if err != nil {
		return awsoidc.Credentials{}, err
	}
	token, err := awsoidc.GetOIDCToken(ctx, awsoidc.TokenOptions{Audience: audience, V3: c.TokenVersion == "v3"})
	if err != nil {
		return awsoidc.Credentials{}, err
	}

	sessionName := awsoidc.SanitizeSessionName(c.RoleSessionName)
	return awsoidc.AssumeRole(ctx, awsoidc.AssumeRoleOptions{
		RoleARN:          c.RoleARN,
		RoleSessionName:  sessionName,
		WebIdentityToken: token,
		DurationSeconds:  int32(c.SessionDuration), //nolint:gosec
		Region:           c.Region,
		// The profile --refresh-credentials writes runs this again, so it
		// must not read that profile.
		IgnoreSharedConfig: c.RefreshCredentials || c.PrintCredentials,
		Endpoint:           c.STSEndpoint,
	})
}

// audience is the aud claim to request: --audience, or the organization ID.
func (c *cli) audience() (string, error) {
	if c.Audience != "" {
		return c.Audience, nil
	}
	orgID := os.Getenv("CIRCLE_ORGANIZATION_ID")
	if orgID == "" {
		return "", fmt.Errorf("--role-arn needs $CIRCLE_ORGANIZATION_ID, the audience of the CircleCI OIDC token, and it is empty (or pass --audience)")
	}
	return orgID, nil
}

// exportCredsToEnv writes temporary AWS credentials to $BASH_ENV so subsequent
// steps can use them without re-assuming the role. It fails when $BASH_ENV is
// unset, as setup-github-cli does for its token, since later steps would
// silently run without the credentials.
func exportCredsToEnv(creds awsoidc.Credentials) error {
	bashEnv := os.Getenv("BASH_ENV")
	if bashEnv == "" {
		return fmt.Errorf("BASH_ENV must be set to export the assumed-role credentials (pass --set-aws-env-vars=false to skip)")
	}
	return appendToBashEnv(bashEnv, fmt.Sprintf(
		"export AWS_ACCESS_KEY_ID=%s\nexport AWS_SECRET_ACCESS_KEY=%s\nexport AWS_SESSION_TOKEN=%s\n",
		shellQuote(creds.AccessKeyID), shellQuote(creds.SecretAccessKey), shellQuote(creds.SessionToken),
	), true)
}

const pagerExport = `export AWS_PAGER=""`

// disableAWSPager writes export AWS_PAGER="" to $BASH_ENV so subsequent steps
// don't get paged output. It writes the line once however many times it runs,
// and only warns when $BASH_ENV is unset, since a pager is an inconvenience
// rather than a failure.
func disableAWSPager() error {
	bashEnv := os.Getenv("BASH_ENV")
	if bashEnv == "" {
		fmt.Fprintln(os.Stderr, "setup-aws: warning: BASH_ENV is not set, so the AWS CLI pager stays on in later steps")
		return nil
	}
	content, err := os.ReadFile(bashEnv) //nolint:gosec
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if slices.Contains(strings.Split(string(content), "\n"), pagerExport) {
		return nil
	}
	return appendToBashEnv(bashEnv, pagerExport+"\n", false)
}

// appendToBashEnv appends content to the $BASH_ENV file at path. The file can
// hold credentials and is private to the job, so it's created at mode 0600,
// and an existing file this user owns is tightened to 0600. Secret content is
// not written to a file other users can still read or change.
func appendToBashEnv(path, content string, secret bool) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if secret {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if err := checkPrivate(path, info.Mode()); err != nil {
			return err
		}
	}
	if _, err := f.WriteString(content); err != nil {
		return err
	}
	return f.Close()
}

// checkPrivate fails for a $BASH_ENV that other users can read or write, which
// is what is left when the file belongs to another user and so can't be
// tightened.
func checkPrivate(path string, mode fs.FileMode) error {
	if perm := mode.Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o and belongs to another user, so other users could read the credentials; "+
			"point BASH_ENV at a file this user owns, or pass --set-aws-env-vars=false", path, perm)
	}
	return nil
}

// shellQuote single-quotes s for bash, so nothing in it is expanded when
// $BASH_ENV is sourced.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func main() {
	sdk.Run(run)
}

func run(ctx context.Context, client *sdk.Client) error {
	var flags cli
	kCtx := kong.Parse(&flags,
		kong.Name("setup-aws"),
		kong.Description("Install the AWS CLI v2 and optionally configure AWS credentials. Use this function instead of the circleci/aws-cli orb."),
		kong.UsageOnError(),
		functionyaml.Embed(outputs...),
	)
	kCtx.BindTo(ctx, (*context.Context)(nil))
	kCtx.Bind(client)
	return kCtx.Run()
}

// credentialFlags are the flags that only apply with --configure-credentials.
var credentialFlags = []string{
	"profile-name", "aws-access-key-id", "aws-secret-access-key", "region",
	"configure-default-region", "configure-profile-region", "role-arn",
	"role-session-name", "session-duration", "set-aws-env-vars", "source-profile",
	"oidc-token-version", "audience",
}

// sourceProfileIgnoredFlags are the credential flags that --source-profile
// makes no-ops, since it only writes role_arn, source_profile and region.
var sourceProfileIgnoredFlags = []string{
	"aws-access-key-id", "aws-secret-access-key", "role-session-name",
	"session-duration", "set-aws-env-vars", "oidc-token-version", "audience",
}

// refreshIgnoredFlags are the credential flags --refresh-credentials makes
// no-ops: it writes no keys or env vars, and sets the region on the profile it
// writes only.
var refreshIgnoredFlags = []string{
	"aws-access-key-id", "aws-secret-access-key", "set-aws-env-vars",
	"configure-default-region", "configure-profile-region",
}

// warnIgnoredFlags warns about flags the user passed that this combination
// ignores. It looks only at flags on the command line: the key, region and
// session name flags default from env vars a CircleCI job or context commonly
// sets, and those shouldn't trigger a warning.
func (c *cli) warnIgnoredFlags(passed map[string]bool) {
	var ignored []string
	var reason string
	switch {
	case !c.ConfigureCredentials:
		ignored, reason = filterPassed(credentialFlags, passed), "without --configure-credentials"
	case c.RefreshCredentials:
		ignored, reason = filterPassed(refreshIgnoredFlags, passed), "with --refresh-credentials, which only writes credential_process and region to the profile"
	case c.SourceProfile != "":
		ignored, reason = filterPassed(sourceProfileIgnoredFlags, passed), "with --source-profile, which only writes role_arn, source_profile and region"
	}
	if len(ignored) > 0 {
		fmt.Fprintf(os.Stderr, "setup-aws: warning: ignoring %s %s\n", strings.Join(ignored, ", "), reason)
	}
}

// passedFlags returns the names of the flags given on the command line, as
// opposed to those filled in from defaults or env vars.
func passedFlags(kctx *kong.Context) map[string]bool {
	passed := map[string]bool{}
	for _, p := range kctx.Path {
		if p.Flag != nil {
			passed[p.Flag.Name] = true
		}
	}
	return passed
}

// filterPassed returns the entries of names that were passed, as flags.
func filterPassed(names []string, passed map[string]bool) []string {
	var out []string
	for _, n := range names {
		if passed[n] {
			out = append(out, "--"+n)
		}
	}
	return out
}
