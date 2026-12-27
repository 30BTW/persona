package subscriptions

import (
	"errors"
	"strings"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var ErrSchema = errors.New("Choose a subscription space with compatible renewal, payment and status fields and one shared price unit.")

// Display names and field order are editable. Check only the structural
// requirements for reading the two record types and combining their amounts.
func sharedUnit(space *kernel.Space) (string, error) {
	if space == nil {
		return "", ErrSchema
	}
	var sub, payment *kernel.Type
	for _, t := range space.Types {
		switch t.Key {
		case "sub":
			sub = t
		case "payment":
			payment = t
		}
	}
	if sub == nil || payment == nil || len(sub.Flow) == 0 || len(payment.Flow) != 0 {
		return "", ErrSchema
	}
	for _, s := range sub.Flow {
		switch states[s.Name] {
		case Canceled:
			if s.Phase != kernel.Done {
				return "", ErrSchema
			}
		case Active, Pending:
			if s.Phase != kernel.Doing {
				return "", ErrSchema
			}
		case Trial:
			if s.Phase != kernel.Todo {
				return "", ErrSchema
			}
		}
	}
	price, _ := space.Field(sub, "price")
	cycle, _ := space.Field(sub, "cycle")
	renew, _ := space.Field(sub, "renew")
	paid, _ := space.Field(payment, "amount")
	date, _ := space.Field(payment, "date")
	link, _ := space.Field(payment, "sub")
	if price.Kind != kernel.KindNumber || paid.Kind != kernel.KindNumber ||
		price.Unit != paid.Unit || strings.TrimSpace(price.Unit) == "" ||
		cycle.Kind != kernel.KindEnum || renew.Kind != kernel.KindDate || date.Kind != kernel.KindDate ||
		link.Kind != kernel.KindRelation || link.Many || link.Target != "sub" {
		return "", ErrSchema
	}
	return price.Unit, nil
}
