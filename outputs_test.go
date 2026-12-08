package main

import (
	"context"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/assert/cmp"

	"github.com/circleci-functions/toolkit/functionyaml"
	"github.com/circleci-functions/toolkit/sdk/sdktest"

	"github.com/circleci-functions/setup-aws/awsoidc"
)

func TestSetOutputs(t *testing.T) {
	creds := &awsoidc.Credentials{
		AccessKeyID:     "AKIA",
		SecretAccessKey: "secret",
		SessionToken:    "token",
		Expiration:      time.Date(2026, 1, 2, 4, 4, 5, 0, time.FixedZone("x", 3600)),
	}
	cases := []struct {
		name string
		res  result
		want map[string]any
	}{
		{
			name: "assumed role",
			res:  result{Version: "2.34.60", Region: "us-east-1", AccountID: "123456789012", Credentials: creds},
			want: map[string]any{
				"version": "2.34.60", "region": "us-east-1", "account-id": "123456789012",
				"access-key-id": "AKIA", "secret-access-key": "secret", "session-token": "token",
				"expiration": "2026-01-02T03:04:05Z",
			},
		},
		{
			name: "refreshing credentials",
			res:  result{Region: "us-east-1", AccountID: "123456789012"},
			want: map[string]any{"region": "us-east-1", "account-id": "123456789012"},
		},
		{
			name: "install only",
			res:  result{Version: "2.34.60"},
			want: map[string]any{"version": "2.34.60"},
		},
		{
			name: "nothing to set",
			want: map[string]any{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := sdktest.NewServer(t)
			assert.NilError(t, setOutputs(context.Background(), srv.Client(), tc.res))
			assert.Check(t, cmp.DeepEqual(srv.Outputs(), tc.want))
		})
	}
}

func TestSetOutputsAreDeclared(t *testing.T) {
	srv := sdktest.NewServer(t)
	res := result{
		Version: "2.34.60", Region: "us-east-1", AccountID: "123456789012",
		Credentials: &awsoidc.Credentials{AccessKeyID: "a", SecretAccessKey: "s", SessionToken: "t", Expiration: time.Now()},
	}
	assert.NilError(t, setOutputs(context.Background(), srv.Client(), res))
	declared := map[string]bool{}
	for _, o := range outputs {
		declared[o.Name] = true
	}
	for name := range srv.Outputs() {
		assert.Check(t, declared[name], "output %q is set but not declared", name)
	}
}

func TestAccountID(t *testing.T) {
	assert.Equal(t, accountID("arn:aws:iam::123456789012:role/path/Deploy"), "123456789012")
	assert.Equal(t, accountID("arn:aws-cn:iam::123456789012:role/Deploy"), "123456789012")
	assert.Equal(t, accountID("not-an-arn"), "")
	assert.Equal(t, accountID(""), "")
}

func TestOutputsAreValid(t *testing.T) {
	err := functionyaml.Validate(functionyaml.Descriptor{Name: "setup-aws", Outputs: outputs})
	assert.NilError(t, err)
}

func TestSetOutput_OutputsUnavailable(t *testing.T) {
	srv := sdktest.NewServer(t)
	srv.RefuseOutputs()

	err := setOutput(context.Background(), srv.Client(), outputs[0].Name, "value")
	assert.NilError(t, err)
	assert.Check(t, cmp.Len(srv.Outputs(), 0))
}
