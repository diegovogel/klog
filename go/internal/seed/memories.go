package seed

// DemoSeeder::memories, in its order: the golden demo_seed.json holds what
// PHP's seeder writes, so a change there is made here and the golden
// regenerated.

// The authors and children, as indexes into the rows Demo writes.
const (
	sam = iota
	alex
)

const (
	mia = iota
	theo
)

type demoMemory struct {
	days     int // before now, at 19:30 UTC
	author   int
	title    string
	body     []string // one paragraph each
	children []int
	tags     []string
	photo    string // a file of demo-assets
	clipping *demoClipping
}

type demoClipping struct{ url, title, content string }

var demoMemories = []demoMemory{
	{
		days: 4, author: sam, title: "Creek walk in the woods",
		body: []string{
			`We followed the trail down to the creek and Theo insisted on turning over every rock to look for "river bugs."`,
			"Mia found a smooth grey stone she has decided is her lucky one. It is now living in my coat pocket.",
		},
		children: []int{mia, theo},
		tags:     []string{"outdoors", "weekend"},
		photo:    "forest-stream.jpg",
	},
	{
		days: 9, author: alex, title: "Pancake Sunday",
		body: []string{
			"Theo cracked the eggs (mostly into the bowl) and we made a stack taller than was strictly sensible.",
			"He has requested that we make this a forever rule.",
		},
		children: []int{theo},
		tags:     []string{"food", "home"},
	},
	{
		days: 15, author: sam, title: "Slow Saturday morning",
		body: []string{
			"Coffee for us, warm milk for the kids, and a long stretch of nobody needing to be anywhere.",
			"Mia read three chapters out loud while Theo built and demolished the same tower a dozen times.",
		},
		children: []int{mia, theo},
		tags:     []string{"home", "morning"},
		photo:    "kitchen-morning.jpg",
	},
	{
		days: 22, author: sam, title: "Mia's flowers bloomed",
		body: []string{
			"The seeds she planted back in spring finally opened. She checked them every single morning, so this felt earned.",
		},
		children: []int{mia},
		tags:     []string{"garden", "milestones"},
		photo:    "orange-flowers.jpg",
	},
	{
		days: 27, author: alex, title: "Library haul",
		body: []string{
			"Came home with a tower of picture books and one enormous atlas Theo can barely lift but refuses to put down.",
		},
		children: []int{theo},
		tags:     []string{"books"},
		clipping: &demoClipping{
			url:     "https://www.readbrightly.com/best-picture-books/",
			title:   "The Best Picture Books for Every Age",
			content: "<h2>Picture books we keep coming back to</h2><p>A roundup of read-aloud favourites for toddlers through early readers, sorted by age and theme.</p><ul><li>Bedtime and bath-time stories</li><li>Counting and first words</li><li>Big-feelings books for little kids</li></ul>",
		},
	},
	{
		days: 33, author: sam, title: "Tea and a wobbly tooth",
		body: []string{
			"Mia announced her first wobbly tooth over afternoon tea, with the gravity of someone reporting breaking news.",
			"We have been assured the tooth fairy definitely takes requests.",
		},
		children: []int{mia},
		tags:     []string{"milestones"},
		photo:    "afternoon-tea.jpg",
	},
	{
		days: 41, author: sam, title: "Pelicans on the pier",
		body: []string{
			"A whole row of them, completely unbothered by the kids tiptoeing closer for a better look.",
			"Theo has decided pelicans are the best bird and will hear no argument.",
		},
		children: []int{mia, theo},
		tags:     []string{"outdoors", "animals", "seaside"},
		photo:    "pelicans-pier.jpg",
	},
	{
		days: 52, author: alex, title: "First lost tooth",
		body: []string{
			"It finally came out during dinner. Much excitement, slightly less dinner.",
		},
		children: []int{mia},
		tags:     []string{"milestones"},
	},
	{
		days: 63, author: sam, title: "The bear at the wildlife park",
		body: []string{
			"We watched him for ages from the viewing platform. He looked directly at us once and both kids went completely silent.",
		},
		children: []int{mia, theo},
		tags:     []string{"animals", "day-trip"},
		photo:    "brown-bear.jpg",
	},
	{
		days: 74, author: sam, title: "Balloon festival",
		body: []string{
			"Up before sunrise to watch them inflate. Worth every minute of the early alarm.",
			"Theo wants to know how soon he is allowed to ride in one.",
		},
		children: []int{mia, theo},
		tags:     []string{"day-trip", "outdoors"},
		photo:    "hot-air-balloon.jpg",
	},
	{
		days: 88, author: alex, title: "Rainy day fort",
		body: []string{
			"Every cushion in the house was conscripted. The fort had a no-grown-ups rule that lasted until snacks were required.",
		},
		children: []int{mia, theo},
		tags:     []string{"home", "indoors"},
	},
	{
		days: 99, author: sam, title: "The pond at the botanical garden",
		body: []string{
			`Mia counted eleven lily pads and one very smug frog. Theo tried to count the koi and gave up at "lots."`,
		},
		children: []int{mia, theo},
		tags:     []string{"outdoors", "day-trip"},
		photo:    "water-lily.jpg",
	},
	{
		days: 112, author: sam, title: "First real hike",
		body: []string{
			"Both kids made it to the lookout on their own legs, which we are choosing to remember as the headline.",
			"Snacks were deployed strategically. Morale held.",
		},
		children: []int{mia, theo},
		tags:     []string{"outdoors", "milestones"},
		photo:    "mountain-trail.jpg",
	},
	{
		days: 126, author: alex, title: "Theo's drawing phase",
		body: []string{
			"Everything is dinosaurs right now. The fridge has reached capacity. We are rotating exhibits.",
		},
		children: []int{theo},
		tags:     []string{"art"},
	},
	{
		days: 140, author: sam, title: "Blossoms finally out",
		body: []string{
			"The whole street turned pink overnight. We took the long way to school just to walk under them.",
		},
		children: []int{mia},
		tags:     []string{"outdoors", "spring"},
		photo:    "cherry-blossoms.jpg",
	},
	{
		days: 158, author: sam, title: "Soup recipe to keep",
		body: []string{
			"Both kids actually ate it, which makes this a recipe worth bookmarking forever.",
		},
		tags: []string{"food", "recipes"},
		clipping: &demoClipping{
			url:     "https://www.bbcgoodfood.com/recipes/collection/soup-recipes",
			title:   "Cozy Vegetable Soup",
			content: "<h2>Cozy Vegetable Soup</h2><p>A forgiving one-pot soup that scales easily and reheats well.</p><p>Sweat onion, carrot and celery, add stock and whatever vegetables need using up, simmer until tender, finish with a handful of pasta.</p>",
		},
	},
	{
		days: 175, author: alex, title: "Up on the cliffs",
		body: []string{
			"Big wind, bigger views. We held onto hats and the kids held onto us.",
		},
		children: []int{mia, theo},
		tags:     []string{"seaside", "outdoors"},
		photo:    "coast-cliffs.jpg",
	},
	{
		days: 196, author: sam, title: "Theo can ride without training wheels",
		body: []string{
			"Three wobbly metres, then ten, then off down the path with a grin I will not forget.",
		},
		children: []int{theo},
		tags:     []string{"milestones"},
	},
	{
		days: 214, author: sam, title: "Evening field, golden hour",
		body: []string{
			"We let the kids run themselves out before bed. The light was absurd, in the best way.",
		},
		children: []int{mia, theo},
		tags:     []string{"outdoors", "evening"},
		photo:    "golden-field.jpg",
	},
	{
		days: 235, author: alex, title: "Mia's first sleepover",
		body: []string{
			"She packed for a week, stayed one night, and came home full of stories and slightly short on sleep.",
		},
		children: []int{mia},
		tags:     []string{"milestones"},
	},
	{
		days: 258, author: sam, title: "The cabin weekend",
		body: []string{
			"No wifi, one ancient bicycle, and a porch the kids claimed as headquarters.",
			"We will be coming back here.",
		},
		children: []int{mia, theo},
		tags:     []string{"trip", "outdoors"},
		photo:    "cabin-bike.jpg",
	},
	{
		days: 286, author: sam, title: "The white village",
		body: []string{
			"Steep little streets, blue doors, and ice cream that did not survive the walk back to the room.",
		},
		children: []int{mia, theo},
		tags:     []string{"trip", "travel"},
		photo:    "seaside-village.jpg",
	},
	{
		days: 312, author: alex, title: "Planning the trip",
		body: []string{
			"Spent the evening reading up on things to do with kids. Saving this list for later.",
		},
		tags: []string{"travel", "planning"},
		clipping: &demoClipping{
			url:     "https://www.lonelyplanet.com/articles/traveling-with-kids",
			title:   "Tips for Traveling With Young Kids",
			content: "<h2>Traveling with young kids</h2><p>Practical advice on pacing, packing light, and keeping small travellers happy on long days.</p><ul><li>Build in downtime</li><li>Snacks are infrastructure</li><li>Let kids carry their own small bag</li></ul>",
		},
	},
	{
		days: 348, author: sam, title: "Theo started preschool",
		body: []string{
			"Walked in without looking back. I, on the other hand, looked back several times.",
		},
		children: []int{theo},
		tags:     []string{"milestones", "school"},
	},
	{
		days: 392, author: sam, title: "Snow day",
		body: []string{
			"School called it off, so we did too. A snowman was built, named, and mourned the next morning.",
		},
		children: []int{mia, theo},
		tags:     []string{"winter", "home"},
	},
	{
		days: 451, author: alex, title: "Mia's first day of school",
		body: []string{
			"New shoes, enormous backpack, slightly nervous smile. She found her name on the coat hook and that was that.",
		},
		children: []int{mia},
		tags:     []string{"milestones", "school"},
	},
	{
		days: 523, author: sam, title: "Beach day, take one",
		body: []string{
			"Theo was deeply suspicious of the sand and then refused to leave it.",
		},
		children: []int{mia, theo},
		tags:     []string{"seaside", "summer"},
	},
	{
		days: 604, author: sam, title: "Theo says his first sentence",
		body: []string{
			"More toast please. Polite and to the point. We are very proud.",
		},
		children: []int{theo},
		tags:     []string{"milestones", "firsts"},
	},
	{
		days: 712, author: alex, title: "Mia loses her first race and wins the day",
		body: []string{
			"Came fourth, was thrilled regardless, demanded a rematch and a popsicle.",
		},
		children: []int{mia},
		tags:     []string{"sports"},
	},
}
