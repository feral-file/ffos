package playerresponse

import "github.com/google/uuid"

// IsCanonicalShowingKey rejects legacy source-bearing identities without
// rewriting valid opaque IDs. Notifications and direct replies share this rule.
func IsCanonicalShowingKey(key string) bool {
	parsed, err := uuid.Parse(key)
	return err == nil && parsed.String() == key
}
