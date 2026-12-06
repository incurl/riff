package connect

import (
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// maskInstanceSettingSecrets removes the instance's secrets from a setting that is
// about to be RETURNED to a caller.
//
// # Why this exists
//
// The proto marks the secret fields INPUT_ONLY and comments that they are "never
// returned by GetInstanceSetting" — but the converter never honoured that, and the
// field that would have told a client a secret IS stored (`api_key_set`) was never
// set either. So a read returned the raw key:
//
//	GET /api/v1/instance/settings/AI
//	{"providers":[{"api_key":"sk-SECRET-KEY"}]}
//
// The forum's admin payload already did the right thing ("Never populated: the
// password is masked, and this page must not be a way to read it"); this is the same
// rule applied to the memos settings surface.
//
// # The `*_set` COMPANION IS WHAT A CLIENT GETS INSTEAD
//
// An empty secret and "no secret stored" are different answers, and a client that
// cannot tell them apart writes an empty string over a stored credential. So the
// secret is replaced by a boolean that says whether one is stored — the same shape
// `api_key_set` already had.
//
// # The secret is masked, NOT deleted
//
// The stored payload is untouched: the write path reads the secret from the ROW
// (see UpdateInstanceSetting's storage branch), so masking the response does not
// cost the server the credential.
//
// A caller that IS allowed to see the secret (a superuser writing a new value) is
// unaffected, because the WRITE path never goes through this function: it returns
// the request's own value.
func maskInstanceSettingSecrets(setting *v1.InstanceSetting) {
	if setting == nil {
		return
	}

	switch value := setting.GetValue().(type) {
	case *v1.InstanceSetting_StorageSetting_:
		maskStorageSecrets(value.StorageSetting)
	case *v1.InstanceSetting_NotificationSetting_:
		maskNotificationSecrets(value.NotificationSetting)
	case *v1.InstanceSetting_AiSetting:
		maskAISecrets(value.AiSetting)
	default:
		// A setting that carries no secret (GENERAL, TAGS, MEMO_RELATED, ACCESS).
	}
}

// maskStorageSecrets masks the S3 secrets in a storage setting.
func maskStorageSecrets(setting *v1.InstanceSetting_StorageSetting) {
	if setting == nil {
		return
	}

	for _, storage := range setting.GetStorages() {
		if storage == nil {
			continue
		}

		config, ok := storage.GetConfig().(*v1.InstanceSetting_Storage_S3Config_)
		if !ok {
			continue
		}

		maskPerStorageS3Secret(config.S3Config)
	}

	maskLegacyS3Secret(setting.GetS3Config())
}

// maskPerStorageS3Secret masks one per-storage S3 configuration's secret.
func maskPerStorageS3Secret(config *v1.InstanceSetting_Storage_S3Config) {
	if config == nil {
		return
	}

	config.AccessKeySecretSet = config.GetAccessKeySecret() != ""
	config.AccessKeySecret = ""
}

// maskLegacyS3Secret masks the legacy S3 configuration's secret.
//
// The legacy shape is a SEPARATE message from the per-storage one, so it needs its
// own masking: a helper written for one would leave the other in the clear.
func maskLegacyS3Secret(config *v1.InstanceSetting_StorageSetting_S3Config) {
	if config == nil {
		return
	}

	config.AccessKeySecretSet = config.GetAccessKeySecret() != ""
	config.AccessKeySecret = ""
}

// maskNotificationSecrets masks the SMTP password.
func maskNotificationSecrets(setting *v1.InstanceSetting_NotificationSetting) {
	if setting == nil {
		return
	}

	email := setting.GetEmail()
	if email == nil {
		return
	}

	email.SmtpPasswordSet = email.GetSmtpPassword() != ""
	email.SmtpPassword = ""
}

// maskAISecrets masks every provider's API key.
func maskAISecrets(setting *v1.InstanceSetting_AISetting) {
	if setting == nil {
		return
	}

	for _, provider := range setting.GetProviders() {
		if provider == nil {
			continue
		}

		provider.ApiKeySet = provider.GetApiKey() != ""
		provider.ApiKey = ""
	}
}

// maskedInstanceSetting masks a decoded setting's secrets.
//
// It is a separate function so the WRITE path can call the unmasked converter: a
// save returns the request's own value, and masking it there would answer an
// administrator's save with a blank secret.
func maskedInstanceSetting(setting *v1.InstanceSetting) *v1.InstanceSetting {
	maskInstanceSettingSecrets(setting)

	return setting
}
