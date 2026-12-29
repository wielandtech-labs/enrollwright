// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"strings"
)

// NumberField is a place where a directory can have the student number already.
type NumberField string

// Every place. ExtensionAttribute has a number from 1 to 15 after it.
const (
	NumberInUsername           NumberField = "username"
	NumberInEmployeeNumber     NumberField = "employeeNumber" // in Active Directory
	NumberInEmployeeID         NumberField = "employee_id"    // in Google
	NumberInExtensionAttribute NumberField = "extensionAttribute"
)

var allTargets = []Target{TargetAD, TargetEntra, TargetGoogle}

// numberFields returns the places that a target can have.
func numberFields(target Target, isFile bool) []NumberField {
	places := []NumberField{NumberInUsername}
	if isFile {
		return places
	}
	if target == TargetGoogle {
		return append(places, NumberInEmployeeID)
	}
	if target == TargetAD {
		places = append(places, NumberInEmployeeNumber)
	}
	for n := 1; n <= 15; n++ {
		places = append(places, NumberField(fmt.Sprint(NumberInExtensionAttribute, n)))
	}
	return places
}

func (c *checker) adopt(root *section, out *Settings) {
	s := root.section("adopt", "student_number_from")
	names := make([]string, len(allTargets))
	for i, target := range allTargets {
		names[i] = string(target)
	}
	places := s.section("student_number_from", names...)
	for i, target := range allTargets {
		node := places.fields[names[i]]
		if node == nil {
			continue
		}
		if len(out.Targets) > 0 && !slices.Contains(out.Targets, target) {
			c.add(node.Line, places.join(names[i]), "not listed under targets")
			continue
		}
		_, isFile := out.FileTargets[target]
		allowed := numberFields(target, isFile)
		text := make([]string, len(allowed))
		for i, place := range allowed {
			text[i] = string(place)
		}
		var place NumberField
		if optional(places, names[i], "one of: "+strings.Join(text, ", "), &place, oneOf(allowed...)) {
			if out.NumberFields == nil {
				out.NumberFields = map[Target]NumberField{}
			}
			out.NumberFields[target] = place
		}
	}
}
