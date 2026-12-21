package oauth

import (
	"errors"
	"html/template"
	"math"
	"net/http"
	"strconv"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

func browserAdvice(f oauthErrorFields, retryAfter string) (string, string) {
	if f.Code == "rate_limited" || f.Category == "rate_limited" || f.Category == "provider_rate_limited" || f.providerStatus == http.StatusTooManyRequests {
		wait := "Подождите несколько минут"
		var api *amocrm.APIError
		var remote *serviceapi.Error
		if errors.As(f.cause, &api) && api.RetryAfter > 0 {
			retryAfter = strconv.Itoa(int(math.Ceil(api.RetryAfter.Seconds())))
		} else if errors.As(f.cause, &remote) && remote.RetryAfter > 0 {
			retryAfter = strconv.Itoa(int(math.Ceil(remote.RetryAfter.Seconds())))
		}
		if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
			wait = "Подождите " + strconv.Itoa(seconds) + " с"
		}
		return "Слишком много попыток подключения", wait + " и снова откройте ссылку установки виджета."
	}
	if f.Category == "deadline_exceeded" || f.providerStatus == http.StatusRequestTimeout || serviceapi.ErrorCode(f.cause) == serviceapi.DeadlineExceeded {
		return "Время ожидания ответа истекло", "Не удалось завершить подключение вовремя. Через несколько минут снова откройте ссылку установки виджета."
	}
	if f.providerStatus >= 500 && f.providerStatus <= 599 {
		return "amoCRM временно недоступна", "Не удалось подключить виджет из-за ошибки на стороне amoCRM.\n\nПопробуйте снова открыть ссылку установки через несколько минут."
	}
	if f.Category == "provider_exchange_unavailable" {
		var api *amocrm.APIError
		if errors.As(f.cause, &api) && api.Category == amocrm.OAuthCategoryInvalidClient {
			return "Не удалось авторизовать виджет", "amoCRM не приняла данные виджета. Обратитесь в нашу поддержку и укажите название виджета."
		}
	}
	switch f.Category {
	case "provider_account_unavailable":
		switch f.providerStatus {
		case http.StatusPaymentRequired:
			return "Проверьте лицензию amoCRM", "Возможно, срок действия лицензии amoCRM истёк. Чтобы оформить или продлить лицензию, обратитесь к нам или к партнёру amoCRM.\n\nКогда доступ восстановится, снова откройте ссылку установки виджета."
		case http.StatusForbidden:
			return "Нет доступа к данным аккаунта", "Попросите администратора amoCRM проверить ваши права на установку виджета. Затем снова откройте исходную ссылку установки."
		case http.StatusUnauthorized:
			return "Не удалось подтвердить доступ к amoCRM", "Снова откройте ссылку установки виджета и разрешите доступ к аккаунту amoCRM.\n\nЕсли ошибка повторится, обратитесь к администратору аккаунта."
		}
		return "Не удалось получить данные аккаунта", "Проверьте, открывается ли ваш аккаунт amoCRM. Через несколько минут снова перейдите по исходной ссылке установки."
	case "user_denied":
		return "Доступ не предоставлен", "Чтобы подключить виджет, снова откройте ссылку установки и подтвердите доступ в amoCRM."
	case "widget_archived":
		return "Виджет в архиве", "Новые установки закрыты. Уточните у поддержки, какие виджеты доступны."
	case "invalid_state", "oauth_code_expired_or_used":
		return "Начните подключение заново", "Эту попытку авторизации нельзя продолжить. Снова откройте исходную ссылку установки и подтвердите доступ в amoCRM."
	}
	return "Не удалось подключить виджет", "Подождите несколько минут и снова откройте исходную ссылку установки. Если ошибка повторится, обратитесь в поддержку."
}

func writeErrorPage(w http.ResponseWriter, status int, failure oauthErrorFields) {
	title, advice := browserAdvice(failure, w.Header().Get("Retry-After"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(status)
	_ = errorPage.Execute(w, struct{ Title, Advice string }{title, advice})
}

var errorPage = template.Must(template.New("oauth-error").Parse(`<!doctype html>
<html lang="ru">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body{margin:0;background:#f3f6fa;color:#192942;font:17px/1.55 system-ui,sans-serif}
main{max-width:30rem;margin:12vh auto;padding:clamp(22px,5vw,44px);background:white;border-radius:20px;box-shadow:0 8px 36px #182d5010}
h1{font-size:clamp(24px,5vw,30px);line-height:1.2;margin:14px 0}
strong{font-size:14px;color:#2862a9}
p{white-space:pre-line;margin-bottom:0}
</style>
<main>
<strong>Подключение виджета к amoCRM</strong>
<h1>{{.Title}}</h1>
<p>{{.Advice}}</p>
</main>
</html>`))
