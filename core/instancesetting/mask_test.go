package instancesetting

import (
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
)

func fullNotificationEmail() *storepb.InstanceNotificationSetting_EmailSetting {
	return &storepb.InstanceNotificationSetting_EmailSetting{
		Enabled:      true,
		SmtpHost:     "smtp.example.com",
		SmtpPort:     587,
		SmtpUsername: "bot@example.com",
		SmtpPassword: "stored-password",
		FromEmail:    "bot@example.com",
		FromName:     "Memos Bot",
		ReplyTo:      "support@example.com",
		UseTls:       true,
	}
}

func notificationWithEmail(email *storepb.InstanceNotificationSetting_EmailSetting) *storepb.InstanceNotificationSetting {
	return &storepb.InstanceNotificationSetting{Email: email}
}

func TestValidateNotificationUpdateMask(t *testing.T) {
	valid := []string{
		"notification_setting",
		"notification_setting.email",
		"notification_setting.email.enabled",
		"notification_setting.email.smtp_host",
		"notification_setting.email.smtp_port",
		"notification_setting.email.smtp_username",
		"notification_setting.email.smtp_password",
		"notification_setting.email.use_tls",
		"notification_setting.email.use_ssl",
		"notification_setting.email.from_email",
		"notification_setting.email.from_name",
		"notification_setting.email.reply_to",
	}
	require.NoError(t, ValidateNotificationUpdateMask(valid))
	// An empty mask means whole replacement and never reaches validation, but
	// the function itself has no paths to reject.
	require.NoError(t, ValidateNotificationUpdateMask(nil))

	for _, path := range []string{
		"",
		"email",
		"notification_setting.email.smtp",
		"notification_setting.email.host",
		"notification_setting.general",
		"general_setting",
		"notification_setting.email.smtp_host.suffix",
		"NOTIFICATION_SETTING",
	} {
		err := ValidateNotificationUpdateMask([]string{path})
		require.Error(t, err, "path %q must be rejected", path)
		require.Contains(t, err.Error(), "invalid update_mask path")
	}

	// One bad path fails the whole mask, even when the others are valid.
	err := ValidateNotificationUpdateMask([]string{"notification_setting.email.from_name", "bogus"})
	require.Error(t, err)
}

func TestApplyNotificationUpdateMaskLeavesUnlistedFieldsUntouched(t *testing.T) {
	existing := notificationWithEmail(fullNotificationEmail())
	update := notificationWithEmail(&storepb.InstanceNotificationSetting_EmailSetting{
		FromEmail: "new-sender@example.com",
	})

	merged := ApplyNotificationUpdateMask(existing, update, []string{"notification_setting.email.from_email"})

	// The listed field takes the incoming value.
	require.Equal(t, "new-sender@example.com", merged.GetEmail().GetFromEmail())
	// Everything else, including the secret, stays at its stored value.
	require.Equal(t, "smtp.example.com", merged.GetEmail().GetSmtpHost())
	require.Equal(t, int32(587), merged.GetEmail().GetSmtpPort())
	require.Equal(t, "bot@example.com", merged.GetEmail().GetSmtpUsername())
	require.Equal(t, "stored-password", merged.GetEmail().GetSmtpPassword())
	require.Equal(t, "Memos Bot", merged.GetEmail().GetFromName())
	require.Equal(t, "support@example.com", merged.GetEmail().GetReplyTo())
	require.True(t, merged.GetEmail().GetEnabled())
	require.True(t, merged.GetEmail().GetUseTls())
	require.False(t, merged.GetEmail().GetUseSsl())

	// The stored input must not be mutated.
	require.Equal(t, "bot@example.com", existing.GetEmail().GetFromEmail())
}

func TestApplyNotificationUpdateMaskMergesMultipleLeaves(t *testing.T) {
	existing := notificationWithEmail(fullNotificationEmail())
	update := notificationWithEmail(&storepb.InstanceNotificationSetting_EmailSetting{
		Enabled:  false,
		FromName: "Renamed Bot",
		UseTls:   false,
		UseSsl:   true,
	})

	merged := ApplyNotificationUpdateMask(existing, update, []string{
		"notification_setting.email.enabled",
		"notification_setting.email.from_name",
		"notification_setting.email.use_tls",
		"notification_setting.email.use_ssl",
	})

	require.False(t, merged.GetEmail().GetEnabled())
	require.Equal(t, "Renamed Bot", merged.GetEmail().GetFromName())
	require.False(t, merged.GetEmail().GetUseTls())
	require.True(t, merged.GetEmail().GetUseSsl())
	// Unlisted connection fields remain.
	require.Equal(t, "smtp.example.com", merged.GetEmail().GetSmtpHost())
	require.Equal(t, "stored-password", merged.GetEmail().GetSmtpPassword())
}

func TestApplyNotificationUpdateMaskDropsEmptyMaskedPassword(t *testing.T) {
	existing := notificationWithEmail(fullNotificationEmail())
	// The incoming message even carries different connection values, but the
	// password path alone is masked: the empty secret must not clear the stored
	// one. The service independently rejects an identity change without a
	// password, so the merge only guarantees the credential survives.
	update := notificationWithEmail(&storepb.InstanceNotificationSetting_EmailSetting{
		SmtpPassword: "",
	})

	merged := ApplyNotificationUpdateMask(existing, update, []string{"notification_setting.email.smtp_password"})
	require.Equal(t, "stored-password", merged.GetEmail().GetSmtpPassword())

	// A non-empty masked password replaces the stored one.
	update.Email.SmtpPassword = "rotated-password"
	merged = ApplyNotificationUpdateMask(existing, update, []string{"notification_setting.email.smtp_password"})
	require.Equal(t, "rotated-password", merged.GetEmail().GetSmtpPassword())
}

func TestApplyNotificationUpdateMaskWholeEmailReplacesMessage(t *testing.T) {
	existing := notificationWithEmail(fullNotificationEmail())
	incoming := &storepb.InstanceNotificationSetting_EmailSetting{
		Enabled:   false,
		SmtpHost:  "smtp2.example.com",
		SmtpPort:  465,
		FromEmail: "other@example.com",
		UseSsl:    true,
	}

	merged := ApplyNotificationUpdateMask(existing, notificationWithEmail(incoming), []string{"notification_setting.email"})
	require.Equal(t, incoming, merged.GetEmail())
	require.Empty(t, merged.GetEmail().GetSmtpPassword(), "whole-email replacement keeps exactly what was sent")

	merged = ApplyNotificationUpdateMask(existing, notificationWithEmail(incoming), []string{"notification_setting"})
	require.Equal(t, incoming, merged.GetEmail())
}

func TestApplyNotificationUpdateMaskOnUnsetExisting(t *testing.T) {
	update := notificationWithEmail(&storepb.InstanceNotificationSetting_EmailSetting{
		FromName: "First Bot",
	})

	// Nothing stored yet: the masked field is applied onto an empty email.
	merged := ApplyNotificationUpdateMask(notificationWithEmail(&storepb.InstanceNotificationSetting_EmailSetting{}), update,
		[]string{"notification_setting.email.from_name"})
	require.Equal(t, "First Bot", merged.GetEmail().GetFromName())
	require.Empty(t, merged.GetEmail().GetSmtpHost())

	// A nil existing and a nil incoming email still produces an empty email message.
	merged = ApplyNotificationUpdateMask(nil, &storepb.InstanceNotificationSetting{},
		[]string{"notification_setting.email.enabled"})
	require.NotNil(t, merged.GetEmail())
	require.False(t, merged.GetEmail().GetEnabled())
}
