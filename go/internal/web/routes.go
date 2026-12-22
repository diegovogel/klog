package web

// table is the route table of architecture 2.1: the 41 routes of
// routes/web.php in file order except row 36 (planned difference 2), then
// the rows PHP serves outside routes/web.php.
func (s *Server) table() []Route {
	rows := []Route{
		{Name: "pwa.manifest", Method: "GET", Pattern: "/manifest.webmanifest", Access: Public, Handle: s.pwaManifest, PHP: "routes/web.php closure"},
		{Name: "offline", Method: "GET", Pattern: "/offline", Access: Public, Handle: s.offline, PHP: "routes/web.php closure, offline.blade.php"},
		{Name: "login", Method: "GET", Pattern: "/login", Access: Guest, Handle: s.showLogin, PHP: "Auth/LoginController@showLoginForm"},
		{Method: "POST", Pattern: "/login", Access: Guest, Body: AnyBody, Handle: s.login, PHP: "LoginController@login, Requests/Auth/LoginRequest.php"},
		{Name: "demo.login", Method: "POST", Pattern: "/demo/login", Access: Guest, Limit: "10", Body: AnyBody, Handle: s.demoLogin, PHP: "Auth/DemoLoginController@store"},
		{Name: "invites.show", Method: "GET", Pattern: "/invites/{token}", Access: Guest, Handle: s.showInvite, PHP: "Auth/InviteController@show"},
		{Name: "invites.accept", Method: "POST", Pattern: "/invites/{token}", Access: Guest, Body: AnyBody, Handle: s.acceptInvite, PHP: "InviteController@accept, AcceptInviteRequest.php"},
		{Name: "logout", Method: "POST", Pattern: "/logout", Access: Auth, Body: AnyBody, Handle: s.logout, PHP: "LoginController@logout"},
		{Name: "two-factor.challenge", Method: "GET", Pattern: "/two-factor/challenge", Access: Auth, Handle: s.showChallenge, PHP: "Auth/TwoFactorChallengeController@show"},
		{Name: "two-factor.verify", Method: "POST", Pattern: "/two-factor/challenge", Access: Auth, Body: AnyBody, Handle: s.verifyChallenge, PHP: "TwoFactorChallengeController@verify, TwoFactorChallengeRequest.php"},
		{Name: "two-factor.resend", Method: "POST", Pattern: "/two-factor/resend", Access: Auth, Limit: "5", Body: AnyBody, Handle: s.resendCode, PHP: "TwoFactorChallengeController@resend"},
		{Name: "media.show", Method: "GET", Pattern: "/media/{filename}", Access: Member, Handle: s.showMedia, PHP: "MediaController@show"},
		{Name: "url-check", Method: "GET", Pattern: "/url-check", Access: Member, Limit: "30", Handle: s.checkURL, PHP: "UrlCheckController@check, CheckUrlRequest.php"},
		{Name: "uploads.init", Method: "POST", Pattern: "/uploads/init", Access: Member, Limit: LimitDemoWrites, Body: AnyBody, Handle: s.initUpload, PHP: "UploadController@init, InitUploadRequest.php"},
		{Name: "uploads.chunk", Method: "POST", Pattern: "/uploads/{uploadSession}/chunk", Access: Member, Limit: LimitDemoChunks, Body: ChunkFiles, Bind: []string{"uploadSession"}, Handle: s.storeChunk, PHP: "UploadController@chunk, StoreChunkRequest.php"},
		{Name: "uploads.cancel", Method: "DELETE", Pattern: "/uploads/{uploadSession}", Access: Member, Limit: LimitDemoWrites, Body: AnyBody, Bind: []string{"uploadSession"}, Handle: s.cancelUpload, PHP: "UploadController@cancel, CancelUploadRequest.php"},
		{Method: "GET", Pattern: "/{$}", Access: Member, Handle: s.feed, PHP: "routes/web.php closure, memory-feed.blade.php"},
		{Name: "search", Method: "GET", Pattern: "/search", Access: Member, Handle: s.search, PHP: "SearchController@index, SearchRequest.php"},
		{Name: "memories.create", Method: "GET", Pattern: "/memories/create", Access: Member, Handle: s.createMemory, PHP: "routes/web.php closure"},
		{Name: "memories.store", Method: "POST", Pattern: "/memories", Access: Member, Limit: LimitDemoWrites, Body: MemoryFiles, Handle: s.storeMemory, PHP: "routes/web.php closure, StoreMemoryRequest.php"},
		{Name: "memories.destroy", Method: "DELETE", Pattern: "/memories/{memory}", Access: Member, Limit: LimitDemoWrites, Body: AnyBody, Bind: []string{"memory"}, Handle: s.destroyMemory, PHP: "routes/web.php closure"},
		{Name: "settings", Method: "GET", Pattern: "/settings", Access: Member, Handle: s.showSettings, PHP: "SettingsController@show"},
		{Name: "two-factor.authenticator.setup", Method: "GET", Pattern: "/settings/two-factor/authenticator/setup", Access: Member, Handle: s.showAuthenticatorSetup, PHP: "TwoFactorSettingsController@showAuthenticatorSetup"},
		{Name: "settings.account.update", Method: "PATCH", Pattern: "/settings/account", Access: Member, Demo: true, Body: AnyBody, Handle: s.updateAccount, PHP: "AccountSettingsController@update, UpdateAccountRequest.php"},
		{Name: "settings.password.update", Method: "PATCH", Pattern: "/settings/password", Access: Member, Demo: true, Body: AnyBody, Handle: s.updatePassword, PHP: "AccountSettingsController@updatePassword, UpdatePasswordRequest.php"},
		{Name: "settings.log-out-other-devices", Method: "POST", Pattern: "/settings/log-out-other-devices", Access: Member, Demo: true, Body: AnyBody, Handle: s.logOutOtherDevices, PHP: "AccountSettingsController@logOutOtherDevices, LogOutOtherDevicesRequest.php"},
		{Name: "two-factor.enable", Method: "POST", Pattern: "/settings/two-factor/enable", Access: Member, Demo: true, Body: AnyBody, Handle: s.enableTwoFactor, PHP: "TwoFactorSettingsController@enable"},
		{Name: "two-factor.disable", Method: "POST", Pattern: "/settings/two-factor/disable", Access: Member, Demo: true, Body: AnyBody, Handle: s.disableTwoFactor, PHP: "TwoFactorSettingsController@disable"},
		{Name: "two-factor.recovery-codes", Method: "POST", Pattern: "/settings/two-factor/recovery-codes", Access: Member, Demo: true, Body: AnyBody, Handle: s.regenerateRecoveryCodes, PHP: "TwoFactorSettingsController@regenerateRecoveryCodes"},
		{Name: "two-factor.authenticator.confirm", Method: "POST", Pattern: "/settings/two-factor/authenticator/confirm", Access: Member, Demo: true, Body: AnyBody, Handle: s.confirmAuthenticator, PHP: "TwoFactorSettingsController@confirmAuthenticator"},
		{Name: "settings.screenshots.status", Method: "GET", Pattern: "/settings/screenshots/status", Access: Admin, Handle: s.screenshotStatus, PHP: "ScreenshotSettingsController@status"},
		{Name: "settings.maintainer-email.update", Method: "PATCH", Pattern: "/settings/maintainer-email", Access: Admin, Demo: true, Body: AnyBody, Handle: s.updateMaintainerEmail, PHP: "AppSettingsController@updateMaintainerEmail, UpdateMaintainerEmailRequest.php"},
		{Name: "settings.two-factor-expiration.update", Method: "PATCH", Pattern: "/settings/two-factor-expiration", Access: Admin, Demo: true, Body: AnyBody, Handle: s.updateTwoFactorExpiration, PHP: "AppSettingsController@updateTwoFactorExpiration, UpdateTwoFactorExpirationRequest.php"},
		{Name: "settings.screenshots.update", Method: "PATCH", Pattern: "/settings/screenshots", Access: Admin, Demo: true, Body: AnyBody, Handle: s.updateScreenshots, PHP: "ScreenshotSettingsController@updateFlag"},
		{Name: "settings.screenshots.install", Method: "POST", Pattern: "/settings/screenshots/install", Access: Admin, Demo: true, Body: AnyBody, Handle: s.installScreenshots, PHP: "ScreenshotSettingsController@install (planned difference 2)"},
		{Name: "settings.users.invite", Method: "POST", Pattern: "/settings/users/invite", Access: Admin, Demo: true, Body: AnyBody, Handle: s.inviteUser, PHP: "UserManagementController@invite, InviteUserRequest.php"},
		{Name: "settings.users.resend-invite", Method: "POST", Pattern: "/settings/users/{user}/resend-invite", Access: Admin, Demo: true, Body: AnyBody, Bind: []string{"user"}, Handle: s.resendInvite, PHP: "UserManagementController@resendInvite"},
		{Name: "settings.users.role.update", Method: "PATCH", Pattern: "/settings/users/{user}/role", Access: Admin, Demo: true, Body: AnyBody, Bind: []string{"user"}, Handle: s.updateUserRole, PHP: "UserManagementController@updateRole, UpdateUserRoleRequest.php"},
		{Name: "settings.users.deactivate", Method: "POST", Pattern: "/settings/users/{user}/deactivate", Access: Admin, Demo: true, Body: AnyBody, Bind: []string{"user"}, Handle: s.deactivateUser, PHP: "UserManagementController@deactivate"},
		{Name: "settings.users.reactivate", Method: "POST", Pattern: "/settings/users/{user}/reactivate", Access: Admin, Demo: true, Body: AnyBody, Bind: []string{"user"}, Handle: s.reactivateUser, PHP: "UserManagementController@reactivate"},

		{Name: "assets.show", Method: "GET", Pattern: "/assets/{version}/{path...}", Access: Static, Handle: s.asset, PHP: "bootstrap/app.php, AssetController.php"},
	}
	if s.d.Config.HealthCheck {
		rows = append(rows, Route{Method: "GET", Pattern: "/up", Access: Static, Handle: s.health, PHP: "bootstrap/app.php health route"})
	}
	for _, p := range publicFiles {
		rows = append(rows, Route{Method: "GET", Pattern: p, Access: Static, Handle: s.publicFile, PHP: "public/ (nginx)"})
	}
	return rows
}

// publicFiles are the patterns of the files nginx served from public/.
var publicFiles = []string{"/sw.js", "/robots.txt", "/favicon.ico", "/favicon.svg", "/favicon-96x96.png", "/apple-touch-icon.png", "/icons/{name}"}
