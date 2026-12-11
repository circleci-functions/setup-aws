package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/arn"

	"github.com/circleci-functions/toolkit/functionyaml"
	"github.com/circleci-functions/toolkit/sdk"

	"github.com/circleci-functions/setup-aws/awsoidc"
)

// outputs are the values setup-aws hands to later steps in the job, read with
// ${{ steps.<id>.outputs.<name> }}.
var outputs = []functionyaml.Output{
	{Name: "access-key-id", Type: "string", Secret: true, Description: "Access key ID of the credentials from assuming --role-arn via OIDC. Not set with --refresh-credentials or --source-profile."},
	{Name: "secret-access-key", Type: "string", Secret: true, Description: "Secret access key of the credentials from assuming --role-arn via OIDC. Not set with --refresh-credentials or --source-profile."},
	{Name: "session-token", Type: "string", Secret: true, Description: "Session token of the credentials from assuming --role-arn via OIDC. Not set with --refresh-credentials or --source-profile."},
	{Name: "expiration", Type: "string", Description: "When the assumed-role credentials stop working, as an RFC 3339 UTC timestamp. Not set with --refresh-credentials or --source-profile."},
	{Name: "account-id", Type: "string", Description: "AWS account ID from --role-arn, when one is given."},
	{Name: "region", Type: "string", Description: "The AWS region: --region, or $AWS_DEFAULT_REGION when --region isn't passed. Set whenever --configure-credentials or --refresh-credentials is on and that value isn't empty, whether or not --configure-default-region or --configure-profile-region wrote it to the AWS config."},
	{Name: "version", Type: "string", Description: "Version of the AWS CLI on PATH once the step has run, whether setup-aws installed it or it was already there. Not set when there is no aws on PATH."},
}

// result is what a run has to report to later steps.
type result struct {
	Version     string
	Region      string
	AccountID   string
	Credentials *awsoidc.Credentials
}

// accountID returns the account in a role ARN, or "" when roleARN is empty or
// isn't an ARN with an account.
func accountID(roleARN string) string {
	parsed, err := arn.Parse(roleARN)
	if err != nil {
		return ""
	}
	return parsed.AccountID
}

// setOutputs sets the outputs that have a value. A run outside a job is not an
// error.
func setOutputs(ctx context.Context, client *sdk.Client, res result) error {
	type output struct{ name, value string }
	values := []output{
		{"version", res.Version},
		{"region", res.Region},
		{"account-id", res.AccountID},
	}
	if creds := res.Credentials; creds != nil {
		values = append(values,
			output{"access-key-id", creds.AccessKeyID},
			output{"secret-access-key", creds.SecretAccessKey},
			output{"session-token", creds.SessionToken},
		)
		if !creds.Expiration.IsZero() {
			values = append(values, output{"expiration", creds.Expiration.UTC().Format(time.RFC3339)})
		}
	}
	for _, v := range values {
		if v.value == "" {
			continue
		}
		if err := setOutput(ctx, client, v.name, v.value); err != nil {
			return err
		}
	}
	return nil
}

func setOutput(ctx context.Context, client *sdk.Client, name string, value any) error {
	err := client.SetOutput(ctx, name, value)
	if err != nil && !errors.Is(err, sdk.ErrNoServer) && !errors.Is(err, sdk.ErrOutputsUnavailable) {
		return fmt.Errorf("set output %s: %w", name, err)
	}
	return nil
}
