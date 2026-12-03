package self

import (
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
)

func requestWithStringParameters(values map[string]string) *api.DXAPIEndPointRequest {
	aepr := &api.DXAPIEndPointRequest{ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{}}
	for k, v := range values {
		aepr.ParameterValues[k] = &api.DXAPIEndPointRequestParameterValue{Owner: aepr, Value: v}
	}
	return aepr
}

// SelfLoginCaptchaV3 reads the captcha from the pre-key data the decryption step leaves in EncryptionParameters.
// When that step left none (an endpoint type whose unpack does not set PRE_KEY_DATA), the handler answers an
// error naming what is missing instead of panicking on the type assertion (BUG-013).
func TestSelfLoginCaptchaV3WithoutPreKeyDataIsAnError(t *testing.T) {
	for name, params := range map[string]utils.JSON{
		"no encryption parameters": nil,
		"no PRE_KEY_DATA":          {"PRE_KEY_INDEX": "1"},
		"PRE_KEY_DATA not JSON":    {"PRE_KEY_DATA": "text"},
	} {
		t.Run(name, func(t *testing.T) {
			aepr := requestWithStringParameters(map[string]string{
				"user_login_id": "someone", "user_login_password": "pw", "organization_uid": "",
				"captcha_id": "c1", "captcha_text": "abc",
			})
			aepr.EncryptionParameters = params
			s := &DxmSelf{}
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panicked: %v", r)
					}
				}()
				err = s.SelfLoginCaptchaV3(aepr)
			}()
			if err == nil {
				t.Fatal("want an error")
			}
		})
	}
}
