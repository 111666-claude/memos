package instancesetting

import (
	"slices"

	"github.com/pkg/errors"
	"google.golang.org/protobuf/proto"

	storepb "github.com/usememos/memos/proto/gen/store"
)

// Notification update_mask paths, relative to InstanceSetting. They mirror the
// proto field names: the notification setting, its email message, and the
// email leaves.
const (
	// NotificationSettingPath masks the whole NotificationSetting.
	NotificationSettingPath = "notification_setting"
	// EmailSettingPath masks the whole EmailSetting message.
	EmailSettingPath = NotificationSettingPath + ".email"
)

// notificationEmailFieldPaths lists the EmailSetting leaves a mask may name.
var notificationEmailFieldPaths = []string{
	EmailSettingPath + ".enabled",
	EmailSettingPath + ".smtp_host",
	EmailSettingPath + ".smtp_port",
	EmailSettingPath + ".smtp_username",
	EmailSettingPath + ".smtp_password",
	EmailSettingPath + ".use_tls",
	EmailSettingPath + ".use_ssl",
	EmailSettingPath + ".from_email",
	EmailSettingPath + ".from_name",
	EmailSettingPath + ".reply_to",
}

// notificationMaskPaths is every path ApplyNotificationUpdateMask accepts.
var notificationMaskPaths = append(
	[]string{NotificationSettingPath, EmailSettingPath},
	notificationEmailFieldPaths...,
)

// ValidateNotificationUpdateMask rejects a mask that names anything other
// than notification setting fields. It is only called for a non-empty mask;
// an absent or empty mask means a whole-setting replacement and is handled by
// the caller.
func ValidateNotificationUpdateMask(paths []string) error {
	for _, path := range paths {
		if path == "" || !slices.Contains(notificationMaskPaths, path) {
			return errors.Errorf("invalid update_mask path %q for notification setting", path)
		}
	}
	return nil
}

// ApplyNotificationUpdateMask merges the masked fields of update into a clone
// of existing, leaving every unlisted field at its stored value. The mask must
// have passed ValidateNotificationUpdateMask.
//
// The write-only smtp_password keeps its empty-means-unchanged rule here as
// well: an empty value on the masked password is dropped, so the stored
// credential survives until the service checks whether a changed connection
// identity requires a new one.
func ApplyNotificationUpdateMask(existing, update *storepb.InstanceNotificationSetting, paths []string) *storepb.InstanceNotificationSetting {
	merged := &storepb.InstanceNotificationSetting{}
	if existing != nil {
		merged.Email = cloneEmailSetting(existing.Email)
	}

	// A whole-message path replaces the message, and no leaf path can add
	// anything beyond it.
	if slices.Contains(paths, NotificationSettingPath) {
		return update
	}

	incoming := update.GetEmail()
	if slices.Contains(paths, EmailSettingPath) {
		merged.Email = cloneEmailSetting(incoming)
		return merged
	}
	if merged.Email == nil {
		merged.Email = &storepb.InstanceNotificationSetting_EmailSetting{}
	}
	if incoming == nil {
		return merged
	}

	for _, path := range paths {
		switch path {
		case EmailSettingPath + ".enabled":
			merged.Email.Enabled = incoming.Enabled
		case EmailSettingPath + ".smtp_host":
			merged.Email.SmtpHost = incoming.SmtpHost
		case EmailSettingPath + ".smtp_port":
			merged.Email.SmtpPort = incoming.SmtpPort
		case EmailSettingPath + ".smtp_username":
			merged.Email.SmtpUsername = incoming.SmtpUsername
		case EmailSettingPath + ".smtp_password":
			if incoming.SmtpPassword != "" {
				merged.Email.SmtpPassword = incoming.SmtpPassword
			}
		case EmailSettingPath + ".use_tls":
			merged.Email.UseTls = incoming.UseTls
		case EmailSettingPath + ".use_ssl":
			merged.Email.UseSsl = incoming.UseSsl
		case EmailSettingPath + ".from_email":
			merged.Email.FromEmail = incoming.FromEmail
		case EmailSettingPath + ".from_name":
			merged.Email.FromName = incoming.FromName
		case EmailSettingPath + ".reply_to":
			merged.Email.ReplyTo = incoming.ReplyTo
		default:
			// Every path passed ValidateNotificationUpdateMask; the message-level
			// paths were handled above, so nothing remains to apply.
		}
	}
	return merged
}

// NotificationMaskSuppliesPassword reports whether the caller explicitly
// supplied a new SMTP password through the mask: either message-level path
// carrying a non-empty value, or the password leaf with a non-empty value.
// An empty password never counts, since it means "keep the stored one".
func NotificationMaskSuppliesPassword(update *storepb.InstanceNotificationSetting, paths []string) bool {
	if update.GetEmail().GetSmtpPassword() == "" {
		return false
	}
	return slices.Contains(paths, NotificationSettingPath) ||
		slices.Contains(paths, EmailSettingPath) ||
		slices.Contains(paths, EmailSettingPath+".smtp_password")
}

func cloneEmailSetting(email *storepb.InstanceNotificationSetting_EmailSetting) *storepb.InstanceNotificationSetting_EmailSetting {
	if email == nil {
		return nil
	}
	return proto.CloneOf(email)
}
