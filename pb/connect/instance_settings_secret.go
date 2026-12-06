package connect

import (
	"google.golang.org/protobuf/encoding/protojson"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// preserveStoredSecrets puts the STORED secret back into a request that carries
// none.
//
// # Why this is needed
//
// The secret fields are INPUT_ONLY: a read masks them, so a client that reads the
// setting and saves it back sends an EMPTY secret — because that is what it was
// given. Without this, the save would CLEAR the stored credential:
//
//	read   -> {"access_key_secret": ""}          (masked)
//	save   -> the row's payload is written from the request
//	         -> {"accessKeyId": "AKIA", ...} with no secret at all
//
// PocketBase's own S3 configuration survives that (applyStorageSetting keeps the
// stored secret), so the instance LOOKS configured while the row that holds the
// credential is empty — and the row is what the next boot reads.
//
// # The rule
//
// A request that carries NO secret keeps the stored one; a request that carries one
// REPLACES it. An empty secret is indistinguishable from an absent one on the wire,
// and the input-only contract means the client cannot echo the stored value back.
//
// # It is applied to the request BEFORE it is marshalled
//
// The stored payload is what the next boot reads, so the secret has to be IN the
// payload that is written — not merely preserved in PocketBase's live settings.
func preserveStoredSecrets(request *v1.InstanceSetting, storedPayload string) {
	if request == nil {
		return
	}

	switch value := request.GetValue().(type) {
	case *v1.InstanceSetting_StorageSetting_:
		preserveStorageSecrets(value.StorageSetting, storedPayload)
	case *v1.InstanceSetting_NotificationSetting_:
		preserveNotificationSecret(value.NotificationSetting, storedPayload)
	case *v1.InstanceSetting_AiSetting:
		preserveAISecrets(value.AiSetting, storedPayload)
	default:
		// A setting with no secret in it.
	}
}

// preserveStorageSecrets keeps the stored S3 secret when the request carries none.
func preserveStorageSecrets(setting *v1.InstanceSetting_StorageSetting, storedPayload string) {
	if setting == nil {
		return
	}

	stored := storedS3Secrets(storedPayload)
	if len(stored) == 0 {
		return
	}

	for _, storage := range setting.GetStorages() {
		if storage == nil {
			continue
		}

		config, ok := storage.GetConfig().(*v1.InstanceSetting_Storage_S3Config_)
		if !ok || config.S3Config == nil {
			continue
		}

		if config.S3Config.GetAccessKeySecret() != "" {
			continue
		}

		if secret, found := stored[storedS3Key(config.S3Config.GetAccessKeyId(), config.S3Config.GetEndpoint(), config.S3Config.GetRegion())]; found {
			config.S3Config.AccessKeySecret = secret
		}
	}

	legacy := setting.GetS3Config()
	if legacy != nil && legacy.GetAccessKeySecret() == "" {
		if secret, found := stored[storedS3Key(legacy.GetAccessKeyId(), legacy.GetEndpoint(), legacy.GetRegion())]; found {
			legacy.AccessKeySecret = secret
		}
	}
}

// storedS3Key identifies an S3 configuration by the scope that authorises it.
//
// The scope is the access key id, the endpoint and the region — NOT the secret,
// which is what is being looked up. It is the same triple the frontend's
// `hasReusableS3Credential` matches on, so the client and the server agree on which
// credential a configuration reuses.
//
// The two S3Config shapes are separate messages with the same three fields, so the
// key is built from the fields rather than from the message.
func storedS3Key(accessKeyID, endpoint, region string) string {
	return accessKeyID + "|" + endpoint + "|" + region
}

// storedS3Secrets reads the secrets out of a stored payload.
func storedS3Secrets(storedPayload string) map[string]string {
	if storedPayload == "" {
		return nil
	}

	secrets := map[string]string{}

	// The legacy shape.
	var legacy v1.InstanceSetting_StorageSetting
	if err := protojson.Unmarshal([]byte(storedPayload), &legacy); err == nil {
		if config := legacy.GetS3Config(); config != nil && config.GetAccessKeySecret() != "" {
			secrets[storedS3Key(config.GetAccessKeyId(), config.GetEndpoint(), config.GetRegion())] = config.GetAccessKeySecret()
		}
	}

	// The per-storage shape.
	var setting v1.InstanceSetting_StorageSetting
	if err := protojson.Unmarshal([]byte(storedPayload), &setting); err == nil {
		for _, storage := range setting.GetStorages() {
			if storage == nil {
				continue
			}

			config, ok := storage.GetConfig().(*v1.InstanceSetting_Storage_S3Config_)
			if !ok || config.S3Config == nil {
				continue
			}

			if secret := config.S3Config.GetAccessKeySecret(); secret != "" {
				secrets[storedS3Key(config.S3Config.GetAccessKeyId(), config.S3Config.GetEndpoint(), config.S3Config.GetRegion())] = secret
			}
		}
	}

	return secrets
}

// preserveNotificationSecret keeps the stored SMTP password when the request carries
// none.
//
// The rule is upstream's and the form's own: "leave blank to keep the existing SMTP
// password". The mailer applies it to PocketBase's live settings, but the stored
// payload is what the next boot reads, so it needs the same rule.
//
// # BUT ONLY FOR THE SAME RELAY
//
// A blank password on a DIFFERENT relay means "this one needs no auth": carrying the
// old credential to a server the operator just typed would hand it over. The mailer
// already refuses that (mail.WithPreservedPassword), and the stored payload must
// refuse it too — otherwise the row would keep a password for a relay that no longer
// uses it, and the next boot would restore it.
//
// The relay is identified by its HOST, exactly as mail.WithPreservedPassword
// identifies it — that function is the authority on which password belongs to which
// relay, and the two must agree or one of them will disagree with the other.
func preserveNotificationSecret(setting *v1.InstanceSetting_NotificationSetting, storedPayload string) {
	if setting == nil {
		return
	}

	email := setting.GetEmail()
	if email == nil || email.GetSmtpPassword() != "" || storedPayload == "" {
		return
	}

	var stored v1.InstanceSetting_NotificationSetting
	if err := protojson.Unmarshal([]byte(storedPayload), &stored); err != nil {
		return
	}

	storedEmail := stored.GetEmail()
	if storedEmail == nil || storedEmail.GetSmtpPassword() == "" {
		return
	}

	// A DIFFERENT RELAY: the operator typed a new server, and a blank password there
	// means "no auth". The old credential must not follow it.
	//
	// The comparison is on the HOST ALONE, which is mail.WithPreservedPassword's own
	// rule and therefore the authority: the same host on a different port is the same
	// operator's relay, and a stricter comparison here would silently drop a
	// credential the mailer had kept.
	if storedEmail.GetSmtpHost() != email.GetSmtpHost() {
		return
	}

	email.SmtpPassword = storedEmail.GetSmtpPassword()
}

// preserveAISecrets keeps the stored API keys when the request carries none.
//
// The keys are matched by the provider's ID, which is what identifies a provider
// across a read and a save.
func preserveAISecrets(setting *v1.InstanceSetting_AISetting, storedPayload string) {
	if setting == nil || storedPayload == "" {
		return
	}

	var stored v1.InstanceSetting_AISetting
	if err := protojson.Unmarshal([]byte(storedPayload), &stored); err != nil {
		return
	}

	byID := map[string]string{}
	for _, provider := range stored.GetProviders() {
		if provider == nil {
			continue
		}

		if secret := provider.GetApiKey(); secret != "" {
			byID[provider.GetId()] = secret
		}
	}

	for _, provider := range setting.GetProviders() {
		if provider == nil || provider.GetApiKey() != "" {
			continue
		}

		if secret, found := byID[provider.GetId()]; found {
			provider.ApiKey = secret
		}
	}
}
