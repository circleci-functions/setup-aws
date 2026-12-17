# setup-aws

Installs the AWS CLI v2 for the rest of the job, and — when you ask it to —
configures AWS credentials in `~/.aws/credentials` and `~/.aws/config`.

Use this function instead of the `circleci/aws-cli` orb.

Declare the function in a top-level `functions:` block, then call it as a step.
Each flag in the [table below](#flags) is a `with:` key, written without its
leading `--`:

```yaml
functions:
  setup-aws: github.com/circleci-functions/setup-aws@<version>

jobs:
  deploy:
    docker:
      - image: cimg/base:current
    steps:
      - setup-aws:
          with:
            version: 2.13.0
      - run: aws --version
```

`circleci function add setup-aws` writes the `functions:` entry for you.

Later steps pick up `aws` automatically. The install is skipped when the
requested version is already present (pass `--override-installed` to force a
reinstall). For `latest`, any AWS CLI v2 already on `PATH` counts; a v1 is
replaced with v2.

By default `AWS_PAGER=""` is appended to `$BASH_ENV`, once per job, so AWS CLI
commands never block waiting for pager input. Pass `--enable-aws-pager` to opt
out. If `$BASH_ENV` isn't set, setup-aws warns and leaves the pager on.

## Choosing a version

`--version` takes `latest` or a full AWS CLI v2 version. Anything else, such as
`2.13`, is rejected before installing. An exact version skips the install only
when that exact version is already installed:

```yaml
      - setup-aws:
          with:
            version: 2.13.0
```

On Alpine the official installer can't run (it needs glibc), so setup-aws runs
`apk add aws-cli` and gets whatever version the package repository has.
`--version`, `--install-dir`, `--binary-dir` and `--use-brew` are ignored there,
with a warning when you set them. On `python:*-alpine` images, whose own
libpython can stop that package's `aws` from starting, setup-aws adds an `aws`
to `/usr/local/bin` that runs it with Alpine's libpython instead.

On macOS you can install through Homebrew instead of the official installer with
`--use-brew`.

The official installers are verified before they run. On Linux, the zip's PGP
signature must match the AWS CLI team key published in the
[AWS CLI install guide](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html).
On macOS, `pkgutil --check-signature` must show the package signed by Amazon's
Apple Developer ID. Alpine (`apk`) and `--use-brew` installs are left to the
package manager.

## Configuring credentials

Add `--configure-credentials` to configure AWS credentials after installing.
Without it, setup-aws only installs the CLI.

The access key, secret and session token are written straight to
`~/.aws/credentials` (or `$AWS_SHARED_CREDENTIALS_FILE`) at mode 0600, so they
never appear on a command line. Region and role settings go through
`aws configure set`, except with `--refresh-credentials`, which writes
`~/.aws/config` itself.

### Static access keys

By default the access key and secret are read from `$AWS_ACCESS_KEY_ID` and
`$AWS_SECRET_ACCESS_KEY`, and the region from `$AWS_DEFAULT_REGION`. If either
key is empty, setup-aws fails before installing rather than writing an empty
profile:

```yaml
      - setup-aws:
          with:
            configure-credentials: true
            region: us-east-1
```

Static keys are only written to `~/.aws/credentials`. Unlike assumed-role
credentials, they aren't exported to `$BASH_ENV`.

### OIDC role assumption

Set `--role-arn` to mint a CircleCI OIDC token and call
`sts:AssumeRoleWithWebIdentity` for temporary credentials. The assumed-role
credentials are also exported to `$BASH_ENV` (turn that off with
`--set-aws-env-vars=false`). setup-aws fails if `$BASH_ENV` isn't set, rather
than leaving later steps without them:

```yaml
      - setup-aws:
          with:
            configure-credentials: true
            role-arn: arn:aws:iam::123456789012:role/Deploy
            region: us-east-1
```

Before this works, AWS needs to trust CircleCI's tokens. Create an IAM OIDC
identity provider for `https://oidc.circleci.com/org/<organization-id>` with
your organization ID as the audience, and give the role a trust policy that
lets that provider call `sts:AssumeRoleWithWebIdentity`. setup-aws mints the
token with the `circleci` CLI, which every job has, and uses
`$CIRCLE_ORGANIZATION_ID` as the audience. See
[Using OpenID Connect tokens in jobs](https://circleci.com/docs/guides/permissions-authentication/openid-connect-tokens/).

`--role-session-name` defaults to `$CIRCLE_JOB`.

STS needs a region. setup-aws takes it from `--region`, `$AWS_REGION`,
`$AWS_DEFAULT_REGION` or the shared AWS config, and fails before installing
anything or minting a token when none of them sets one.

To mint a V3 token, whose `sub` claim names the checkout and config sources,
pass `--oidc-token-version=v3`. `--audience` sets the token's `aud` claim
(default `$CIRCLE_ORGANIZATION_ID`); AWS recommends `sts.amazonaws.com`. The
role's trust policy has to accept both.

The exported credentials are plain text in `$BASH_ENV`, which setup-aws keeps
at mode 0600. CircleCI only masks project and context secrets, not values
minted during the job, so a later `env` or `set -x` prints them. Pass
`--set-aws-env-vars=false` if later steps only need `~/.aws/credentials`.

### Credentials that refresh, for long jobs and any shell

The credentials above expire with the session, an hour by default, and reach
later steps through `$BASH_ENV`, which only bash reads. For a job that runs
longer, or an image without bash such as `hashicorp/terraform`, set
`--refresh-credentials`:

```yaml
functions:
  setup-aws: github.com/circleci-functions/setup-aws@<version>

jobs:
  terraform:
    docker:
      - image: hashicorp/terraform:1.17.2
    steps:
      - checkout
      - setup-aws:
          with:
            install: false
            refresh-credentials: true
            role-arn: arn:aws:iam::123456789012:role/Terraform
            region: us-east-1
            oidc-token-version: v3
            audience: sts.amazonaws.com
      - run: terraform init && terraform apply -auto-approve
```

setup-aws assumes the role once, so a role or trust policy that doesn't work
fails this step, then writes a profile to `~/.aws/config` (or
`$AWS_CONFIG_FILE`) whose
[`credential_process`](https://docs.aws.amazon.com/sdkref/latest/guide/feature-process-credentials.html)
runs a copy of setup-aws kept in `~/.aws/circleci`. Whenever the credentials
it returned expire, the AWS SDK or CLI runs it again, and it mints a new OIDC
token and assumes the role again. Nothing goes to `$BASH_ENV`, so it works in
any shell, and Terraform, the AWS CLI and the AWS SDKs read the profile
themselves.

`--refresh-credentials` implies `--configure-credentials` and needs
`--role-arn` and `--region`. `install: false` skips the AWS CLI when only
credentials are needed. Other credential settings already in that profile,
such as keys from an earlier step, are removed, since the SDKs would use them
first. `$AWS_ACCESS_KEY_ID` and `$AWS_WEB_IDENTITY_TOKEN_FILE` also come ahead
of the profile, so setup-aws warns if they're set. For a profile other than
`default`, set `AWS_PROFILE` in later steps. Not yet supported on Windows.

### Profile-based role assumption

Set `--source-profile` to write `role_arn`, `source_profile` and `--region` into
the named profile instead of assuming the role here. The AWS CLI then assumes
the role itself, using the source profile's base credentials, on each call. The
key, session and `--set-aws-env-vars` flags don't apply in this mode, and
setup-aws warns if you pass them:

```yaml
      - setup-aws:
          with:
            configure-credentials: true
            profile-name: deploy
            role-arn: arn:aws:iam::123456789012:role/Deploy
            source-profile: default
```

setup-aws doesn't create the source profile. It must already hold
credentials, for example from an earlier setup-aws step that configured static
keys.

## Outputs

Give the step an `id` and later steps in the job can read these with
`${{ steps.<id>.outputs.<name> }}`. Unlike `$BASH_ENV`, outputs reach any
step, including other functions' `with:` values. The three credential outputs
are secret, so they are masked in the job's logs.

| Output | Type | Set when | Holds |
|--------|------|----------|-------|
| `access-key-id` | string, secret | `--role-arn` is assumed via OIDC | Access key ID of the assumed-role credentials |
| `secret-access-key` | string, secret | `--role-arn` is assumed via OIDC | Secret access key of the assumed-role credentials |
| `session-token` | string, secret | `--role-arn` is assumed via OIDC | Session token of the assumed-role credentials |
| `expiration` | string | `--role-arn` is assumed via OIDC | When those credentials stop working, as an RFC 3339 UTC timestamp |
| `account-id` | string | `--role-arn` is given | The AWS account ID in the role ARN |
| `region` | string | `--configure-credentials` or `--refresh-credentials` is set and the region isn't empty | The value of `--region`, or `$AWS_DEFAULT_REGION` when `--region` isn't passed. It is set even when `--configure-default-region` and `--configure-profile-region` are both off and nothing is written to the AWS config |
| `version` | string | an `aws` is on `PATH` after the step runs | Version of the AWS CLI, whether the step installed it (`--install`) or it was already there. Not set when there is no `aws` |

The credential outputs are set whether or not `--set-aws-env-vars` is on, and
not with `--refresh-credentials` or `--source-profile`, where setup-aws doesn't
hold one set of credentials for the job.

```yaml
      - setup-aws:
          id: aws
          with:
            configure-credentials: true
            role-arn: arn:aws:iam::123456789012:role/Deploy
            region: us-east-1
            set-aws-env-vars: false
      - run: ./deploy.sh --account ${{ steps.aws.outputs.account-id }}
```

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--install` | true | Install the AWS CLI. `false` skips it, e.g. when only credentials are needed |
| `--version` | `latest` | AWS CLI version to install (e.g. `2.13.0`, `latest`) |
| `--override-installed` | false | Force reinstall even if already installed |
| `--enable-aws-pager` | false | Leave the AWS CLI output pager on instead of disabling it |
| `--install-dir` | `/usr/local/aws-cli` | Installation directory. Linux installer only; the macOS package always installs here |
| `--binary-dir` | `/usr/local/bin` | Directory for the `aws` symlink. Linux installer only; the macOS package always links here |
| `--use-brew` | false | Install via Homebrew (macOS only). Homebrew installs its current version and ignores `--version` |
| `--configure-credentials` | false | Configure credentials after installing |
| `--profile-name` | `default` | AWS credentials profile to configure |
| `--aws-access-key-id` | `$AWS_ACCESS_KEY_ID` | AWS access key ID |
| `--aws-secret-access-key` | `$AWS_SECRET_ACCESS_KEY` | AWS secret access key |
| `--region` | `$AWS_DEFAULT_REGION` | AWS region |
| `--configure-default-region` | true | Set the default region in `~/.aws/config` |
| `--configure-profile-region` | true | Set the region for the named profile |
| `--role-arn` | (empty) | Role ARN to assume via OIDC, or to write with `--source-profile` |
| `--role-session-name` | `$CIRCLE_JOB` | Session name for the assumed role |
| `--session-duration` | `3600` | Session duration in seconds |
| `--set-aws-env-vars` | true | Export assumed-role credentials to `$BASH_ENV` |
| `--oidc-token-version` | `v2` | CircleCI OIDC token to exchange for the role: `v2` or `v3` |
| `--audience` | `$CIRCLE_ORGANIZATION_ID` | `aud` claim of the CircleCI OIDC token |
| `--refresh-credentials` | false | Write a `credential_process` profile that gets new credentials whenever they expire, instead of exporting them. Implies `--configure-credentials` |
| `--source-profile` | (empty) | Source profile for `--role-arn`; writes `role_arn`/`source_profile`/`region` instead of assuming via OIDC |

Credential flags apply only when `--configure-credentials` is set. setup-aws
warns about any you pass without it. Values that only come from env vars, such
as `$AWS_DEFAULT_REGION`, don't trigger the warning.

## Platform support

Linux (amd64, arm64), Alpine Linux, and macOS. Windows is not yet supported.

On Linux the official installer runs as the step's user when it can write to
`--install-dir` and `--binary-dir`, and through `sudo -n` otherwise. Without
root or passwordless sudo, the default directories give way to
`~/.local/aws-cli` and `~/.local/bin`; directories you choose don't, and the
step fails. When `--binary-dir` isn't on `PATH`, setup-aws puts it there for
later steps.

On macOS the package installer runs as root, through `sudo -n` when the step
isn't root, and fails if sudo is missing or asks for a password. `--use-brew`
doesn't need root.
