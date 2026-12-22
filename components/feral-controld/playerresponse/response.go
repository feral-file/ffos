package playerresponse

// OK checks whether the player's result reports ok:true. Most
// player commands return { "message": { "ok": true } }; a few older paths
// return top-level { "ok": true }.
func OK(result interface{}) bool {
	m, ok := result.(map[string]interface{})
	if !ok {
		return false
	}
	if msg, ok := m["message"].(map[string]interface{}); ok {
		okVal, _ := msg["ok"].(bool)
		return okVal
	}
	okVal, _ := m["ok"].(bool)
	return okVal
}

// Runtime returns the host instance and selection generation an accepted
// native reply carries under message.runtime (playercontrol.Native). ok is
// false when either is missing: such a reply cannot say which cast it was.
func Runtime(result interface{}) (instance string, generation uint64, ok bool) {
	m, _ := result.(map[string]interface{})
	msg, _ := m["message"].(map[string]interface{})
	runtime, _ := msg["runtime"].(map[string]interface{})
	instance, _ = runtime["instance"].(string)
	switch g := runtime["generation"].(type) {
	case uint64:
		generation = g
	case float64:
		if g >= 1 && g == float64(uint64(g)) {
			generation = uint64(g)
		}
	case int:
		if g > 0 {
			generation = uint64(g)
		}
	}
	return instance, generation, instance != "" && generation > 0
}
