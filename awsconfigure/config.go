package awsconfigure

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// credentialSourceKeys are the profile keys the AWS SDKs read credentials
// from ahead of credential_process, so a profile with any of them would never
// run it.
var credentialSourceKeys = []string{
	"aws_access_key_id", "aws_secret_access_key", "aws_session_token",
	"role_arn", "source_profile", "credential_source",
	"web_identity_token_file", "role_session_name",
}

// ConfigureCredentialProcess points profile at command for its credentials, by
// writing credential_process (and region, when set) to the shared config file.
// It writes the file itself rather than through `aws configure set`, so the AWS
// CLI doesn't have to be installed. Any other credential source in the profile,
// in either file, is removed, since the SDKs would use it instead.
func ConfigureCredentialProcess(profile, command, region string) error {
	if profile == "" {
		profile = "default"
	}
	if err := checkINIValue(command); err != nil {
		return fmt.Errorf("credential_process: %w", err)
	}

	settings := []setting{{"credential_process", command}}
	if region != "" {
		settings = append(settings, setting{"region", region})
	}
	configPath, err := configFile()
	if err != nil {
		return err
	}
	section := configSection(profile)
	if err := rewriteINI(configPath, func(content string) string {
		return setINI(unsetINI(content, section, credentialSourceKeys), section, settings)
	}); err != nil {
		return err
	}

	credsPath, err := credentialsFile()
	if err != nil {
		return err
	}
	if _, err := os.Stat(credsPath); os.IsNotExist(err) {
		return nil
	}
	return rewriteINI(credsPath, func(content string) string {
		return unsetINI(content, profile, credentialSourceKeys)
	})
}

// configSection is profile's section name in the shared config file, which,
// unlike the credentials file, prefixes every profile but default.
func configSection(profile string) string {
	if profile == "default" {
		return profile
	}
	return "profile " + profile
}

// checkINIValue rejects a value the SDKs' INI parsers would not read back as
// written: one with a line break, or with " #" or " ;", which start a comment.
// Callers avoid a value that starts and ends with a quote, which the Go SDK
// strips.
func checkINIValue(v string) error {
	if strings.ContainsAny(v, "\r\n") {
		return fmt.Errorf("%q contains a line break", v)
	}
	for _, c := range []string{" #", " ;", "\t#", "\t;"} {
		if strings.Contains(v, c) {
			return fmt.Errorf("%q contains %q, which the AWS SDKs read as the start of a comment", v, c)
		}
	}
	return nil
}

// configFile returns the shared config file the AWS SDKs read:
// $AWS_CONFIG_FILE if set, otherwise ~/.aws/config.
func configFile() (string, error) {
	return awsFile("AWS_CONFIG_FILE", "config")
}

// rewriteINI replaces the file at path with edit applied to its content,
// creating it (and its directory) if it doesn't exist. The file ends up at mode
// 0600, as it may hold credentials.
func rewriteINI(path string, edit func(string) string) error {
	content, err := os.ReadFile(path) //nolint:gosec
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if _, err := f.WriteString(edit(string(content))); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return f.Close()
}

// unsetINI returns content without keys in section. Other sections, and other
// keys in section, are kept as they are.
func unsetINI(content, section string, keys []string) string {
	if content == "" {
		return content
	}
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	out := lines[:0]
	in := false
	for _, line := range lines {
		if name, ok := sectionName(line); ok {
			in = name == section
		} else if in {
			if key, _, ok := strings.Cut(line, "="); ok && containsKey(keys, strings.TrimSpace(key)) {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n") + "\n"
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}
