package cards

import "math/rand/v2"

var testAnimals = []struct{ name, emoji, desc string }{
	{"Lion", "🦁", "Big cat, king of the savanna"},
	{"Penguin", "🐧", "Flightless seabird"},
	{"Octopus", "🐙", "Eight-armed sea creature"},
	{"Elephant", "🐘", "Largest land animal"},
	{"Giraffe", "🦒", "Tallest animal"},
	{"Shark", "🦈", "Predatory fish"},
	{"Owl", "🦉", "Nocturnal bird of prey"},
	{"Kangaroo", "🦘", "Hopping marsupial"},
	{"Panda", "🐼", "Black-and-white bear"},
	{"Frog", "🐸", "Jumping amphibian"},
	{"Snail", "🐌", "Slow mollusc with a shell"},
	{"Flamingo", "🦩", "Pink wading bird"},
	{"Sloth", "🦥", "Very slow tree mammal"},
	{"Crab", "🦀", "Sideways-walking crustacean"},
	{"Bee", "🐝", "Honey-making insect"},
	{"Dolphin", "🐬", "Clever marine mammal"},
	{"Turtle", "🐢", "Reptile with a shell"},
	{"Zebra", "🦓", "Striped horse relative"},
	{"Hedgehog", "🦔", "Spiny little mammal"},
	{"Peacock", "🦚", "Bird with a showy tail"},
	{"Unicorn", "🦄", "Mythical horned horse"},
	{"T-Rex", "🦖", "Famous dinosaur"},
	{"Bat", "🦇", "Flying mammal"},
	{"Camel", "🐫", "Desert animal with humps"},
}

// TestDeck is the hardcoded emoji deck: no AI or network needed.
func TestDeck(count int) *Deck {
	all := make([]Card, len(testAnimals))
	for i, a := range testAnimals {
		all[i] = Card{ID: NewID(), Name: a.name, Emoji: a.emoji, Description: a.desc, Fame: 5}
	}
	rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	count = min(count, len(all))
	return NewStaticDeck("Animals (test deck)", all[:count], all[count:])
}
