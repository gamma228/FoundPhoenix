package proxy

import "net/http"

// GatewayBridge lets plugins inject frames into the live Discord Gateway connection.
type GatewayBridge interface {
	SendToUpstream(payload []byte) error
	SendToClient(payload []byte) error
	IsConnected() bool
}

// Hooks connects the proxy engine to the plugin & command engines.
type Hooks interface {
	// REST hooks
	OnRESTRequest(req *http.Request, body []byte) (modifiedBody []byte, syntheticResp *http.Response, block bool)
	OnRESTResponse(req *http.Request, resp *http.Response, body []byte) (modifiedBody []byte)

	// Gateway hooks
	OnGatewayConnected(bridge GatewayBridge, url string)
	OnGatewayDisconnected(bridge GatewayBridge)
	// OnGatewayServerEvent handles Discord -> Phoenix JSON payloads.
	// Return (payload, drop). If drop==true, the event is not forwarded to Phoenix.
	// extraEvents are additional JSON payloads to inject to Phoenix right after.
	OnGatewayServerEvent(payload []byte) (out []byte, drop bool, extraEvents [][]byte)
	// OnGatewayClientEvent handles Phoenix -> Discord JSON payloads.
	OnGatewayClientEvent(payload []byte) (out []byte, drop bool)
}
