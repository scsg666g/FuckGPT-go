package platforms

// chatgptRegisterProtocol ports the protocol mailbox registration flow
// (ChatGPTProtocolRegister.run through plugin.build_protocol_mailbox_adapter).
func chatgptRegisterProtocol(ctx *registerContext) (map[string]any, error) {
	worker := newChatGPTProtocolRegister(ctx.Proxy, ctx.OTP, ctx.log, ctx.CancelCheck)
	if ctx.RefreshBeforeIDs != nil {
		worker.refreshBeforeIDs = ctx.RefreshBeforeIDs
	}
	return worker.run(ctx.Email, ctx.Password)
}
