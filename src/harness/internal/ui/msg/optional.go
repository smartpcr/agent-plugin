package msg

// optional are the title and description of each optional bundle, by the id of
// the group its x.*.yml inserts.
var optional = map[string][2]Key{
	"x.reasoning-translation": {FeatureGuideReasoningTranslation, FeatureGuideReasoningTranslationDesc},
	"x.feature-guide":         {FeatureGuideFeatureGuide, FeatureGuideFeatureGuideDesc},
	"x.browser":               {FeatureGuideBrowser, FeatureGuideBrowserDesc},
	"x.computermcp":           {FeatureGuideComputerMCP, FeatureGuideComputerMCPDesc},
	"x.hooks":                 {FeatureGuideHooks, FeatureGuideHooksDesc},
	"x.forge":                 {FeatureGuideForge, FeatureGuideForgeDesc},
	"x.worktree":              {FeatureGuideWorktree, FeatureGuideWorktreeDesc},
	"x.webhook":               {FeatureGuideWebhook, FeatureGuideWebhookDesc},
	"x.termtools":             {FeatureGuideTermtools, FeatureGuideTermtoolsDesc},
	"x.inspect":               {FeatureGuideInspect, FeatureGuideInspectDesc},
	"x.autoreview":            {FeatureGuideAutoreview, FeatureGuideAutoreviewDesc},
	"x.session-recall":        {FeatureGuideSessionRecall, FeatureGuideSessionRecallDesc},
	"x.timeline":              {FeatureGuideTimeline, FeatureGuideTimelineDesc},
	"x.chat-import":           {FeatureGuideChatImport, FeatureGuideChatImportDesc},
	"x.ralph":                 {FeatureGuideRalph, FeatureGuideRalphDesc},
}

// OptionalFeature is the title and description of the optional bundle whose
// group is id; ok is false for a group the catalogue does not describe.
func OptionalFeature(id string) (title, description Key, ok bool) {
	k, ok := optional[id]
	return k[0], k[1], ok
}
