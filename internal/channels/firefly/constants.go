package firefly

import "time"

const (
	ChannelID = "firefly"

	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
	DefaultSecCHUA   = `"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"`
	ExpressOrigin    = "https://new.express.adobe.com"
	ExpressReferer   = "https://new.express.adobe.com/"

	IMSClientID     = "projectx_webapp"
	IMSDefaultScope = "AdobeID,firefly_api,openid"
	IMSCheckURL     = "https://adobeid-na1.services.adobe.com/ims/check/v6/token?jslVersion=v2-v0.48.0-1-g1e322cb"
	IMSProfileURL   = "https://ims-na1.adobelogin.com/ims/profile/v1"
	IMSProfileURL2  = "https://adobeid-na1.services.adobe.com/ims/profile/v1"
	CreditsURL      = "https://firefly.adobe.io/v1/credits/balance"

	GenerateAPIKey = "projectx_webapp"
	CreditsAPIKey  = "SunbreakWebUI1"

	ImageGenerateURL = "https://firefly-3p.ff.adobe.io/v2/3p-images/generate-async"
	VideoGenerateURL = "https://firefly-3p.ff.adobe.io/v2/3p-videos/generate-async"
	UploadURL        = "https://firefly-3p.ff.adobe.io/v2/storage/image"

	MaxUploadBytes = 10 * 1024 * 1024

	DefaultImageTimeout = 180 * time.Second
	DefaultVideoTimeout = 600 * time.Second
	MinPollInterval     = 500 * time.Millisecond
)

var IMSProfileURLs = []string{IMSProfileURL, IMSProfileURL2}

func BrowserHeaders() map[string]string {
	return map[string]string{
		"user-agent":         DefaultUserAgent,
		"origin":             ExpressOrigin,
		"referer":            ExpressReferer,
		"accept-language":    "en-US,en;q=0.9",
		"sec-ch-ua":          DefaultSecCHUA,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"sec-fetch-site":     "cross-site",
		"sec-fetch-mode":     "cors",
		"sec-fetch-dest":     "empty",
	}
}

func AuthHeaders(token, apiKey, contentType string) map[string]string {
	headers := BrowserHeaders()
	headers["Authorization"] = "Bearer " + token
	headers["x-api-key"] = apiKey
	headers["accept"] = "*/*"
	if contentType != "" {
		headers["content-type"] = contentType
	}
	return headers
}
