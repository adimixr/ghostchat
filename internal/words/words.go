// Package words makes easy-to-type, hard-to-guess passphrases and friendly
// room names from a list of short, common English words.
package words

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
)

const raw = `
ant ape bat bear bee bird boar bull calf camel cat clam cobra colt crab crane
crow deer dingo dog dove duck eagle eel elk emu falcon ferret finch fish fox
frog gecko goat goose gull hare hawk hen heron horse hound ibis jay kiwi koala
lamb lark lemur lion llama lynx mole moose moth mouse mule newt otter owl ox
panda parrot pig pony puma quail rabbit raven robin seal shark sheep sloth
snail snake swan tiger toad trout tuna turtle wasp whale wolf wren yak zebra

acorn amber arch ash aspen bay beach birch bloom blossom breeze brook bush
canyon cave cedar cliff cloud clover coast coral cove creek daisy dawn delta
desert dew dune dusk earth echo elm ember fern field fjord flame flint flower
fog forest frost glade glen grass grove harbor hazel heath hill holly ice iris
island ivy jungle lagoon lake leaf lily lotus maple marsh meadow mesa mist
moon moss mountain oak oasis ocean orchid palm pebble petal pine planet plum
pond poppy prairie rain reef ridge river rock rose sand sea shore sky snow
spring star stone storm stream summit sun thunder tide tree tulip valley
volcano wave willow wind winter

apple apricot bagel banana basil bean berry bread butter cake candy carrot
cherry cocoa coconut cookie corn cream curry date donut fig garlic ginger
grape honey jam kale lemon lime mango melon mint muffin noodle olive onion
orange pasta peach peanut pear pepper pickle pie pizza popcorn potato pumpkin
radish rice salad salt soup spice sugar taco tea toast tomato vanilla waffle
walnut yogurt

azure beige blue bronze brown cyan gold gray green indigo ivory jade lilac
navy pink purple red ruby scarlet silver teal violet white yellow

anchor anvil arrow badge bag ball balloon banner barrel basket beacon bell
bench bicycle blanket boat bolt book boot bottle bow bowl box brick bridge
broom brush bucket button cabin cable camera candle canoe canvas cap card
carpet castle chair chalk chest clock coin comet compass cup curtain desk
diamond drum engine feather fence flag flute fork fountain garden gate gem
glass globe glove guitar hammer harp hat helmet hook horn jacket jar jewel
kettle key kite ladder lamp lantern lens letter lock map marble mask medal
mirror mitten nail needle net notebook oar paddle paint paper pen pencil
piano pillow pipe plate pocket quilt radio raft ribbon ring robot rocket rope
sail scarf shelf shield shoe sled sock spoon stamp string sweater table tent
ticket torch tower toy train trumpet tunnel umbrella vase violin wagon wallet
wheel whistle window wire yarn zipper

able active agile amazing ancient bold brave breezy bright brisk calm careful
cheerful clever cosmic cozy crisp curious daring eager early easy electric
epic fair famous fancy fast fearless fluffy fresh friendly funny gentle giant
glad golden grand happy hidden honest humble jolly kind large lively loud
lucky magic merry mighty misty modern neat nimble noble patient perfect plain
polite proud quick quiet rapid rare ready royal rustic safe shiny silent
simple sleepy smart smooth snowy soft solar solid sparkly speedy spicy steady
strong sunny super sweet swift tall tender tidy tiny tough true vast vivid
warm wild wise witty young zesty
`

// List is the de-duplicated, sorted word list.
var List = func() []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.Fields(raw) {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	sort.Strings(out)
	return out
}()

func pick(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err)
	}
	return int(v.Int64())
}

// Passphrase returns four random words and a two-digit number, e.g.
// "maple-river-cloud-tiger-42": about 42 bits of entropy, which Argon2id
// turns into decades of GPU time for an attacker.
func Passphrase() string {
	parts := make([]string, 0, 5)
	for i := 0; i < 4; i++ {
		parts = append(parts, List[pick(len(List))])
	}
	parts = append(parts, fmt.Sprintf("%d", 10+pick(90)))
	return strings.Join(parts, "-")
}

// PassphraseBits reports the entropy of Passphrase.
func PassphraseBits() float64 { return 4*math.Log2(float64(len(List))) + math.Log2(90) }

// RoomName returns a friendly two-word name such as "amber-fox".
func RoomName() string { return List[pick(len(List))] + "-" + List[pick(len(List))] }
