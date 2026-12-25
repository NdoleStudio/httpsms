package validators

import (
	"context"
	"net/url"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/requests"
	"github.com/stretchr/testify/assert"
)

func TestDelegatedListPaginationBounds(t *testing.T) {
	ctx := context.Background()
	for name, validate := range map[string]func(string, string) url.Values{
		"phones": func(limit, skip string) url.Values {
			r := requests.PhoneIndex{Limit: limit, Skip: skip}
			return (&PhoneHandlerValidator{}).ValidateIndex(ctx, r.Sanitize())
		},
		"messages": func(limit, skip string) url.Values {
			r := requests.MessageIndex{Owner: "+18005550199", Contact: "+18005550100", Limit: limit, Skip: skip}
			return (MessageHandlerValidator{}).ValidateMessageIndex(ctx, r.Sanitize())
		},
		"threads": func(limit, skip string) url.Values {
			r := requests.MessageThreadIndex{Owner: "+18005550199", Limit: limit, Skip: skip}
			return (&MessageThreadHandlerValidator{}).ValidateMessageThreadIndex(ctx, r.Sanitize())
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Empty(t, validate("20", "0"))
			switch name {
			case "phones":
				assert.Empty(t, validate("21", "0"))
				assert.Empty(t, validate("100", "0"))
			case "messages":
				assert.Empty(t, validate("21", "0"))
				assert.Empty(t, validate("50", "0"))
				assert.NotEmpty(t, validate("51", "0").Get("limit"))
				assert.NotEmpty(t, validate("100", "0").Get("limit"))
			case "threads":
				assert.NotEmpty(t, validate("21", "0").Get("limit"))
				assert.NotEmpty(t, validate("50", "0").Get("limit"))
				assert.NotEmpty(t, validate("100", "0").Get("limit"))
			}
			assert.NotEmpty(t, validate("0", "0").Get("limit"))
			assert.NotEmpty(t, validate("1", "18446744073709551616").Get("skip"))
		})
	}
}

func TestValidateMessageIncomingDoesNotRequireTurnstileToken(t *testing.T) {
	validator := &MessageHandlerValidator{}
	request := requests.MessageIncoming{
		Owners: []string{"+18005550199"},
		Limit:  "25",
		Skip:   "0",
	}

	errors := validator.ValidateMessageIncoming(context.Background(), request.Sanitize())

	assert.Empty(t, errors)
}

func TestValidateMessageIncomingRejectsInvalidOwner(t *testing.T) {
	validator := &MessageHandlerValidator{}
	request := requests.MessageIncoming{
		Owners: []string{"not-a-phone-number"},
		Limit:  "25",
		Skip:   "0",
	}

	errors := validator.ValidateMessageIncoming(context.Background(), request.Sanitize())

	assert.NotEmpty(t, errors.Get("owners"))
}

func TestValidateMessageIncomingRejectsStatusOtherThanReceived(t *testing.T) {
	validator := &MessageHandlerValidator{}
	request := requests.MessageIncoming{
		Owners:   []string{"+18005550199"},
		Statuses: []string{"pending"},
		Limit:    "25",
		Skip:     "0",
	}

	errors := validator.ValidateMessageIncoming(context.Background(), request.Sanitize())

	assert.NotEmpty(t, errors.Get("statuses"))
}

func TestValidateMessageIncomingRejectsNumericPaginationOutsideBounds(t *testing.T) {
	validator := &MessageHandlerValidator{}
	request := requests.MessageIncoming{
		Limit: "900000000",
		Skip:  "-1",
	}

	errors := validator.ValidateMessageIncoming(context.Background(), request.Sanitize())

	assert.NotEmpty(t, errors.Get("limit"))
	assert.NotEmpty(t, errors.Get("skip"))

	request.Limit = "18446744073709551616"
	request.Skip = request.Limit
	errors = validator.ValidateMessageIncoming(context.Background(), request.Sanitize())
	assert.NotEmpty(t, errors.Get("limit"))
	assert.NotEmpty(t, errors.Get("skip"))
}
