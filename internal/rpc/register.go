package rpc

import "github.com/gotd/td/tg"

// register wires all supported RPCs onto the dispatcher.
func (h *Handler) register(d *tg.ServerDispatcher) {
	// Help / config.
	d.OnHelpGetConfig(h.helpGetConfig)
	d.OnHelpGetNearestDC(h.helpGetNearestDC)
	d.OnHelpGetAppConfig(h.helpGetAppConfig)
	d.OnHelpGetCountriesList(h.helpGetCountriesList)
	d.OnHelpGetTermsOfServiceUpdate(h.helpGetTermsOfServiceUpdate)
	d.OnHelpGetTimezonesList(h.helpGetTimezonesList)
	d.OnHelpGetPremiumPromo(h.helpGetPremiumPromo)
	d.OnHelpGetPromoData(h.helpGetPromoData)
	d.OnHelpDismissSuggestion(h.helpDismissSuggestion)
	d.OnHelpAcceptTermsOfService(h.helpAcceptTermsOfService)

	// Auth (M2, storage-backed).
	d.OnAuthSendCode(h.authSendCode)
	d.OnAuthSignIn(h.authSignIn)
	d.OnAuthSignUp(h.authSignUp)
	d.OnAuthLogOut(h.authLogOut)
	d.OnAuthExportLoginToken(h.authExportLoginToken)
	d.OnAuthBindTempAuthKey(h.authBindTempAuthKey)
	d.OnAuthImportBotAuthorization(h.authImportBotAuthorization)

	// Bots.
	d.OnBotsSetBotCommands(h.botsSetBotCommands)
	d.OnBotsGetBotCommands(h.botsGetBotCommands)
	d.OnBotsResetBotCommands(h.botsResetBotCommands)
	d.OnMessagesGetBotCallbackAnswer(h.messagesGetBotCallbackAnswer)
	d.OnMessagesSetBotCallbackAnswer(h.messagesSetBotCallbackAnswer)

	// Basic groups.
	d.OnMessagesCreateChat(h.messagesCreateChat)
	d.OnMessagesGetChats(h.messagesGetChats)
	d.OnMessagesGetFullChat(h.messagesGetFullChat)
	d.OnMessagesAddChatUser(h.messagesAddChatUser)
	d.OnMessagesDeleteChatUser(h.messagesDeleteChatUser)
	d.OnMessagesEditChatTitle(h.messagesEditChatTitle)

	// Users (M2, storage-backed).
	d.OnUsersGetUsers(h.usersGetUsers)
	d.OnUsersGetFullUser(h.usersGetFullUser)

	// Contacts.
	d.OnContactsResolveUsername(h.contactsResolveUsername)
	d.OnContactsGetContacts(h.contactsGetContacts)
	d.OnContactsSearch(h.contactsSearch)
	d.OnContactsImportContacts(h.contactsImportContacts)
	d.OnContactsAddContact(h.contactsAddContact)
	d.OnContactsDeleteContacts(h.contactsDeleteContacts)

	// Account.
	d.OnAccountGetNotifySettings(h.accountGetNotifySettings)
	d.OnAccountGetGlobalPrivacySettings(h.accountGetGlobalPrivacySettings)
	d.OnAccountGetPrivacy(h.accountGetPrivacy)
	d.OnAccountGetConnectedBots(h.accountGetConnectedBots)
	d.OnAccountCheckUsername(h.accountCheckUsername)
	d.OnAccountUpdateUsername(h.accountUpdateUsername)

	// Messages.
	d.OnMessagesSendMessage(h.messagesSendMessage)
	d.OnMessagesGetHistory(h.messagesGetHistory)
	d.OnMessagesGetDialogs(h.messagesGetDialogs)
	d.OnMessagesGetSavedHistory(h.messagesGetSavedHistory)
	d.OnMessagesSaveDraft(h.messagesSaveDraft)
	d.OnMessagesGetAllDrafts(h.messagesGetAllDrafts)
	d.OnMessagesReadHistory(h.messagesReadHistory)
	d.OnMessagesEditMessage(h.messagesEditMessage)
	d.OnMessagesForwardMessages(h.messagesForwardMessages)
	d.OnMessagesDeleteMessages(h.messagesDeleteMessages)
	d.OnMessagesUpdatePinnedMessage(h.messagesUpdatePinnedMessage)
	d.OnMessagesSendReaction(h.messagesSendReaction)
	d.OnMessagesGetMessagesReactions(h.messagesGetMessagesReactions)
	d.OnFoldersEditPeerFolders(h.foldersEditPeerFolders)
	d.OnMessagesGetDialogFilters(h.messagesGetDialogFilters)
	d.OnMessagesGetAvailableReactions(h.messagesGetAvailableReactions)
	d.OnMessagesGetStickerSet(h.messagesGetStickerSet)
	d.OnMessagesGetAttachMenuBots(h.messagesGetAttachMenuBots)
	d.OnMessagesGetDialogs(h.messagesGetDialogs)
	d.OnMessagesGetPinnedDialogs(h.messagesGetPinnedDialogs)
	d.OnMessagesGetStickers(h.messagesGetStickers)
	d.OnMessagesGetAllStickers(h.messagesGetAllStickers)
	d.OnMessagesGetEmojiStickers(h.messagesGetEmojiStickers)
	d.OnMessagesGetFavedStickers(h.messagesGetFavedStickers)
	d.OnMessagesGetFeaturedStickers(h.messagesGetFeaturedStickers)
	d.OnMessagesGetFeaturedEmojiStickers(h.messagesGetFeaturedEmojiStickers)
	d.OnMessagesGetRecentStickers(h.messagesGetRecentStickers)
	d.OnMessagesGetSavedGifs(h.messagesGetSavedGifs)
	d.OnMessagesGetPeerDialogs(h.messagesGetPeerDialogs)
	d.OnMessagesSetTyping(h.messagesSetTyping)

	// Updates (stubs until M4).
	d.OnUpdatesGetState(h.updatesGetState)
	d.OnUpdatesGetDifference(h.updatesGetDifference)

	// Media.
	d.OnUploadSaveFilePart(h.uploadSaveFilePart)
	d.OnUploadSaveBigFilePart(h.uploadSaveBigFilePart)
	d.OnMessagesSendMedia(h.messagesSendMedia)
	d.OnUploadGetFile(h.uploadGetFile)

	// Channels (out of scope; stub).
	d.OnChannelsGetMessages(h.channelsGetMessages)

	// Startup feature probes (read-only stubs; see startup_stubs.go).
	d.OnMessagesGetTopReactions(h.messagesGetTopReactions)
	d.OnMessagesGetRecentReactions(h.messagesGetRecentReactions)
	d.OnMessagesGetDefaultTagReactions(h.messagesGetDefaultTagReactions)
	d.OnMessagesGetSavedReactionTags(h.messagesGetSavedReactionTags)
	d.OnAccountGetReactionsNotifySettings(h.accountGetReactionsNotifySettings)
	d.OnMessagesGetAvailableEffects(h.messagesGetAvailableEffects)
	d.OnMessagesGetEmojiGroups(h.messagesGetEmojiGroups)
	d.OnMessagesGetEmojiStickerGroups(h.messagesGetEmojiStickerGroups)
	d.OnMessagesGetEmojiKeywordsLanguages(h.messagesGetEmojiKeywordsLanguages)
	d.OnAccountGetDefaultEmojiStatuses(h.accountGetDefaultEmojiStatuses)
	d.OnAccountGetCollectibleEmojiStatuses(h.accountGetCollectibleEmojiStatuses)
	d.OnMessagesGetQuickReplies(h.messagesGetQuickReplies)
	d.OnAicomposeGetTones(h.aicomposeGetTones)
	d.OnPaymentsGetStarGiftActiveAuctions(h.paymentsGetStarGiftActiveAuctions)
	d.OnPaymentsGetSavedStarGifts(h.paymentsGetSavedStarGifts)
	d.OnHelpGetPeerColors(h.helpGetPeerColors)
	d.OnHelpGetPeerProfileColors(h.helpGetPeerProfileColors)
	d.OnAccountGetThemes(h.accountGetThemes)
	d.OnStoriesGetAllStories(h.storiesGetAllStories)
	d.OnStoriesGetStoriesArchive(h.storiesGetStoriesArchive)
	d.OnStoriesGetPinnedStories(h.storiesGetPinnedStories)
	d.OnMessagesGetPinnedSavedDialogs(h.messagesGetPinnedSavedDialogs)
	d.OnMessagesGetSuggestedDialogFilters(h.messagesGetSuggestedDialogFilters)
	d.OnMessagesGetPeerSettings(h.messagesGetPeerSettings)
	d.OnMessagesSearch(h.messagesSearch)
	d.OnMessagesSearchGlobal(h.messagesSearchGlobal)
	d.OnMessagesGetScheduledHistory(h.messagesGetScheduledHistory)
	d.OnMessagesGetWebPage(h.messagesGetWebPage)
	d.OnMessagesGetWebPagePreview(h.messagesGetWebPagePreview)
	d.OnContactsGetTopPeers(h.contactsGetTopPeers)
	d.OnContactsGetSponsoredPeers(h.contactsGetSponsoredPeers)
	d.OnMessagesGetSponsoredMessages(h.messagesGetSponsoredMessages)
	d.OnAccountGetPassword(h.accountGetPassword)
	d.OnAccountGetContentSettings(h.accountGetContentSettings)
	d.OnAccountGetContactSignUpNotification(h.accountGetContactSignUpNotification)
	d.OnAccountUpdateProfile(h.accountUpdateProfile)
}
