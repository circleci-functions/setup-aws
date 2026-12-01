package awsconfigure_test

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/circleci-functions/setup-aws/awsconfigure"
)

const helperCmd = "'/home/circleci/.aws/circleci/setup-aws' --role-arn='arn:aws:iam::123:role/Deploy' --print-credentials"

func TestConfigureCredentialProcess_DefaultProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // no aws CLI

	assert.NilError(t, awsconfigure.ConfigureCredentialProcess("default", helperCmd, "us-east-1"))

	path := filepath.Join(home, ".aws", "config")
	assert.Equal(t, readFile(t, path), "[default]\ncredential_process = "+helperCmd+"\nregion = us-east-1\n")
	assertMode(t, path, 0o600)
	_, err := os.Stat(filepath.Join(home, ".aws", "credentials"))
	assert.Assert(t, os.IsNotExist(err), "no credentials file should be created")
}

func TestConfigureCredentialProcess_NamedProfileKeepsOthers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".aws", "config")
	assert.NilError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	assert.NilError(t, os.WriteFile(path, []byte("[default]\nregion = eu-west-1\n\n[profile deploy]\noutput = json\n"), 0o644))

	assert.NilError(t, awsconfigure.ConfigureCredentialProcess("deploy", helperCmd, ""))

	assert.Equal(t, readFile(t, path), "[default]\nregion = eu-west-1\n\n[profile deploy]\noutput = json\ncredential_process = "+helperCmd+"\n")
}

// A credential source the SDKs check ahead of credential_process, left by an
// earlier step (such as the circleci/aws-cli orb), would stop it running.
func TestConfigureCredentialProcess_RemovesOtherCredentialSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configPath := filepath.Join(home, ".aws", "config")
	credsPath := filepath.Join(home, ".aws", "credentials")
	assert.NilError(t, os.MkdirAll(filepath.Dir(configPath), 0o700))
	assert.NilError(t, os.WriteFile(configPath, []byte("[default]\nrole_arn = old\nweb_identity_token_file = /tmp/t\nregion = eu-west-1\n"), 0o600))
	assert.NilError(t, os.WriteFile(credsPath, []byte("[default]\naws_access_key_id = OLD\naws_secret_access_key = OLD\naws_session_token = OLD\n\n[other]\naws_access_key_id = KEEP\n"), 0o600))

	assert.NilError(t, awsconfigure.ConfigureCredentialProcess("default", helperCmd, "us-east-1"))

	assert.Equal(t, readFile(t, configPath), "[default]\nregion = us-east-1\ncredential_process = "+helperCmd+"\n")
	assert.Equal(t, readFile(t, credsPath), "[default]\n\n[other]\naws_access_key_id = KEEP\n")
}

func TestConfigureCredentialProcess_HonoursConfigFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config")
	t.Setenv("AWS_CONFIG_FILE", path)

	assert.NilError(t, awsconfigure.ConfigureCredentialProcess("", helperCmd, ""))

	assert.Equal(t, readFile(t, path), "[default]\ncredential_process = "+helperCmd+"\n")
}

func TestConfigureCredentialProcess_RejectsUnreadableValues(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, cmd := range []string{"'/a b/setup-aws' --x='a #b'", "'/x;' --y=' ;z'", "a\nb"} {
		err := awsconfigure.ConfigureCredentialProcess("default", cmd, "")
		assert.ErrorContains(t, err, "credential_process:")
	}
}
