package http

type ErrorResponse struct {
	Message string `json:"message"`
}

// PendingPaymentResponse is returned when a payment was sent but its outcome
// is not known yet. The payment stays pending and is not failed.
type PendingPaymentResponse struct {
	State   string `json:"state"`
	Message string `json:"message"`
}
