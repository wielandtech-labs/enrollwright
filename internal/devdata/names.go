// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import "strings"

// The names are common ones, combined at random. They are not taken from any
// roster.
var firstNames = strings.Fields(`
	Aaliyah Adam Aisha Alex Amara Andre Anika Asher Ava Beatriz Ben Bianca
	Caleb Camila Carlos Chloe Clara Daniel Daria Devon Diego Eli Elena Emma
	Ethan Farah Felix Fiona Gabriel Grace Hana Hannah Hugo Ian Imani Isaac Ivy
	Jada James Jin Jonah Julia Kai Kamal Kara Kenji Kofi Laila Leah Leo Liam
	Lina Lucas Luna Maya Marcus Mei Mila Milo Mohamed Nadia Naomi Nina Noah
	Nora Olivia Omar Oscar Owen Paige Paulo Petra Priya Quinn Rafael Ravi Reza
	Riley Rosa Ruby Sam Sana Sasha Seth Sofia Tala Tariq Theo Tomas Uma Vera
	Victor Wei Wren Yara Yusuf Zane Zoe`)

var lastNames = strings.Fields(`
	Abbott Adeyemi Ahmed Alvarez Anderson Baker Banerjee Barnes Beck Bishop
	Brooks Campbell Carter Castillo Chang Chen Cole Cooper Cruz Dalton Diaz
	Dunn Edwards Ellis Evans Farouk Fischer Fleming Flores Foster Fox Garcia
	Gibson Gomez Grant Green Gupta Haddad Hale Harper Hassan Hayes Hoffman
	Hughes Ibrahim Ito Jackson Jensen Johnson Kaur Keller Khan Kim Kowalski
	Lambert Larsen Lee Lopez Marsh Martin Mbeki Mehta Meyer Mills Morales
	Morgan Nakamura Nguyen Novak Okafor Olsen Ortiz Owens Parker Patel Perez
	Porter Quintero Ramos Reed Reyes Rivera Rossi Russell Santos Sato Schmidt
	Shah Silva Singh Sloan Stone Tanaka Torres Tran Turner Vargas Vega Walsh
	Weber Wells Wong Wright Yamamoto Young Zhang`)

type person struct{ first, middle, last, preferred string }

// sharedNames is how many people at the start of hardNames are called Alex
// Smith. They are put in the same grade, so their usernames collide.
const sharedNames = 3

// hardNames are in every generated district, always as active students. The
// middle name is missing for several of them.
var hardNames = []person{
	{"Alex", "James", "Smith", ""},
	{"Alex", "Jordan", "Smith", ""},
	{"Alex", "", "Smith", ""},
	// Siblings.
	{"Freya", "Rose", "Lindqvist-Moreau", ""},
	{"Anton", "", "Lindqvist-Moreau", "Tony"},
	{"Mary-Kate", "", "Whitfield", ""},
	{"Sean", "Patrick", "O'Malley", ""},
	{"D'Andre", "", "Fields", "Dre"},
	{"Chiara", "", "D’Angelo", ""}, // a typographic apostrophe
	{"José", "", "O'Brien-Núñez", ""},
	{"Zoë", "Renée", "Müller", ""},
	{"Łukasz", "", "Żółkowski", "Luke"}, // Ł has no plain letter to fall back on
	{"Søren", "", "Ångström", ""},
	{"J", "", "Park", ""},
	{"Min", "", "O", ""},
	{"X", "Y", "Z", ""},
	{"Ana Maria", "de los Ángeles", "de la Cruz", "Ana"},
	{"Wilhelmina-Alexandrina", "Bartholomea Christophina", "Featherstonehaugh-Cholmondeley-Wolfeschlegelstein", "Mina"},
}
