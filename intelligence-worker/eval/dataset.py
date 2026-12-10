"""Evaluation dataset: 12 short synthetic documents written for this project (fictional
people, companies and places; no third-party text), each with gold labels:

- category: the expected taxonomy/v1 label
- entities: named entities that a reader would list, with types
- schema + gold: a structured-extraction schema; gold values for fields the text states,
  and None for fields it does not state (any value there counts as invented)
- queries: paraphrased search queries whose best answer is this document

Plus UNRELATED_QUERIES that no document answers (for the semantic-search score cut-off)."""

from __future__ import annotations

from typing import Any

DOCS: list[dict[str, Any]] = [
    {
        "id": "news-bridge",
        "title": "Harbor Bridge reopens after two-year repair",
        "category": "news",
        "text": (
            "The Harbor Bridge in Port Elmsworth reopened to traffic on Monday, 4 March 2024, after a two-year "
            "repair that cost 48 million dollars. Mayor Delia Okonkwo cut the ribbon at 7 a.m. and said the work "
            "had been finished three months ahead of schedule.\n\n"
            "The contractor, Calloway Structures, replaced 120 steel cables and resurfaced the deck. City engineer "
            "Marcus Feld told reporters that the bridge now carries 40,000 vehicles a day and should not need "
            "major work for another thirty years. Commuters had faced detours of up to forty minutes while the "
            "bridge was closed."
        ),
        "entities": [
            ("Harbor Bridge", "location"),
            ("Port Elmsworth", "location"),
            ("Delia Okonkwo", "person"),
            ("Calloway Structures", "organization"),
            ("Marcus Feld", "person"),
            ("4 March 2024", "date"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "mayor": {"type": "string"},
                "contractor": {"type": "string"},
                "cost_million_dollars": {"type": "number"},
                "cables_replaced": {"type": "integer"},
                "chief_architect": {"type": "string"},
                "toll_price": {"type": "number"},
            },
        },
        "gold": {
            "mayor": "Delia Okonkwo",
            "contractor": "Calloway Structures",
            "cost_million_dollars": 48,
            "cables_replaced": 120,
            "chief_architect": None,
            "toll_price": None,
        },
        "queries": ["city bridge back open to cars after renovation", "who repaired the harbor crossing"],
    },
    {
        "id": "news-storm",
        "title": "Storm Hilde knocks out power to 60,000 homes",
        "category": "news",
        "text": (
            "Storm Hilde brought winds of 130 kilometres per hour to the coast of Norvale overnight, leaving "
            "60,000 homes without electricity. The utility company Brightgrid said crews from three regions were "
            "working to restore power by Thursday.\n\n"
            "Emergency services in the town of Kestrel Bay rescued two fishermen whose boat had capsized near "
            "the harbor wall. Regional governor Tomas Varga urged residents to stay indoors and avoid driving "
            "until the warning is lifted on Wednesday evening."
        ),
        "entities": [
            ("Storm Hilde", "other"),
            ("Norvale", "location"),
            ("Brightgrid", "organization"),
            ("Kestrel Bay", "location"),
            ("Tomas Varga", "person"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "storm_name": {"type": "string"},
                "homes_without_power": {"type": "integer"},
                "wind_speed_kmh": {"type": "number"},
                "utility_company": {"type": "string"},
                "fatalities": {"type": "integer"},
                "insurance_cost": {"type": "number"},
            },
        },
        "gold": {
            "storm_name": "Storm Hilde",
            "homes_without_power": 60000,
            "wind_speed_kmh": 130,
            "utility_company": "Brightgrid",
            "fatalities": None,
            "insurance_cost": None,
        },
        "queries": ["hurricane leaves households without electricity", "fishermen rescued after severe weather"],
    },
    {
        "id": "product-kettle",
        "title": "Aurelia ZX electric kettle",
        "category": "product",
        "text": (
            "Aurelia ZX electric kettle. Price: 59.90 EUR. In stock.\n\n"
            "The Aurelia ZX boils 1.7 litres of water in under four minutes and keeps it warm for up to 60 "
            "minutes. The body is brushed stainless steel and the handle stays cool to the touch. Choose from "
            "five temperature presets for green tea, white tea, coffee and baby formula.\n\n"
            "Brand: Kelvin Home. Warranty: 2 years. Add to cart."
        ),
        "entities": [("Aurelia ZX", "product"), ("Kelvin Home", "organization"), ("59.90 EUR", "money")],
        "schema": {
            "type": "object",
            "properties": {
                "product_name": {"type": "string"},
                "brand": {"type": "string"},
                "price": {"type": "number"},
                "capacity_litres": {"type": "number"},
                "in_stock": {"type": "boolean"},
                "weight_kg": {"type": "number"},
                "color": {"type": "string"},
            },
        },
        "gold": {
            "product_name": "Aurelia ZX",
            "brand": "Kelvin Home",
            "price": 59.9,
            "capacity_litres": 1.7,
            "in_stock": True,
            "weight_kg": None,
            "color": None,
        },
        "queries": ["appliance for heating water for tea", "stainless steel kitchen gadget with temperature settings"],
    },
    {
        "id": "product-bike",
        "title": "Vela Trail 29 mountain bike",
        "category": "product",
        "text": (
            "Vela Trail 29 mountain bike. Price: 1,249.00 USD.\n\n"
            "A hardtail mountain bike with 29-inch wheels, a lightweight aluminium frame and 12-speed gearing. "
            "Hydraulic disc brakes give confident stopping in wet conditions, and the 120 mm suspension fork "
            "smooths out rough trails. Available in sizes S, M and L.\n\n"
            "Made by Ridgeback Cycles. Free delivery on orders over 500 USD. Currently out of stock."
        ),
        "entities": [("Vela Trail 29", "product"), ("Ridgeback Cycles", "organization"), ("1,249.00 USD", "money")],
        "schema": {
            "type": "object",
            "properties": {
                "model": {"type": "string"},
                "manufacturer": {"type": "string"},
                "price": {"type": "number"},
                "gears": {"type": "integer"},
                "in_stock": {"type": "boolean"},
                "frame_warranty_years": {"type": "integer"},
            },
        },
        "gold": {
            "model": "Vela Trail 29",
            "manufacturer": "Ridgeback Cycles",
            "price": 1249,
            "gears": 12,
            "in_stock": False,
            "frame_warranty_years": None,
        },
        "queries": ["off-road bicycle with disc brakes", "buy a bike for riding on rough trails"],
    },
    {
        "id": "docs-cli",
        "title": "Installing the Tidewater CLI",
        "category": "documentation",
        "text": (
            "Installing the Tidewater CLI\n\n"
            "Tidewater requires Python 3.11 or newer. Install it with pip:\n"
            "pip install tidewater-cli\n\n"
            "After installation, run tidewater init in your project folder to create a tidewater.toml "
            "configuration file. Set the api_url option to your server address. Use tidewater sync to upload "
            "local changes and tidewater status to see pending files.\n\n"
            "If you see a permission error on Linux, install with the --user flag. The current release is 4.2."
        ),
        "entities": [("Tidewater", "product"), ("Python 3.11", "product"), ("Linux", "product")],
        "schema": {
            "type": "object",
            "properties": {
                "tool_name": {"type": "string"},
                "minimum_python": {"type": "string"},
                "config_file": {"type": "string"},
                "current_release": {"type": "string"},
                "license": {"type": "string"},
            },
        },
        "gold": {
            "tool_name": "Tidewater CLI",
            "minimum_python": "3.11",
            "config_file": "tidewater.toml",
            "current_release": "4.2",
            "license": None,
        },
        "queries": ["how do I set up the command line tool", "configuration file for syncing project files"],
    },
    {
        "id": "ref-volcano",
        "title": "Mount Kerrigan",
        "category": "reference",
        "text": (
            "Mount Kerrigan is a stratovolcano in the Aldmoor Range, rising to 3,412 metres above sea level. "
            "It is the highest peak of the island of Vessa.\n\n"
            "The volcano last erupted in 1887, when ash fell on the town of Lindqvist forty kilometres to the "
            "east. Geologist Ines Haraldsen mapped its lava flows in 1952. Today the slopes are part of the "
            "Kerrigan National Park, which was founded in 1961 and protects alpine meadows and a population of "
            "mountain goats."
        ),
        "entities": [
            ("Mount Kerrigan", "location"),
            ("Aldmoor Range", "location"),
            ("Vessa", "location"),
            ("Lindqvist", "location"),
            ("Ines Haraldsen", "person"),
            ("Kerrigan National Park", "location"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "name": {"type": "string"},
                "height_m": {"type": "integer"},
                "last_eruption_year": {"type": "integer"},
                "island": {"type": "string"},
                "first_ascent_year": {"type": "integer"},
            },
        },
        "gold": {
            "name": "Mount Kerrigan",
            "height_m": 3412,
            "last_eruption_year": 1887,
            "island": "Vessa",
            "first_ascent_year": None,
        },
        "queries": ["volcanic mountain that erupted in the nineteenth century", "tallest summit on the island"],
    },
    {
        "id": "ref-composer",
        "title": "Elena Marchetti (composer)",
        "category": "reference",
        "text": (
            "Elena Marchetti (born 12 May 1921 in Verano, died 3 January 1999) was a composer known for her "
            "string quartets and film scores. She studied at the Royal Conservatory of Aldbridge under Paul "
            "Ostrowski.\n\n"
            "Her opera The Glass Orchard premiered in 1958. Marchetti married the painter Jonas Weller in 1950. "
            "She wrote the music for more than forty films and received the Aldbridge Medal in 1975."
        ),
        "entities": [
            ("Elena Marchetti", "person"),
            ("Verano", "location"),
            ("Royal Conservatory of Aldbridge", "organization"),
            ("Paul Ostrowski", "person"),
            ("The Glass Orchard", "other"),
            ("Jonas Weller", "person"),
            ("Aldbridge Medal", "other"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "full_name": {"type": "string"},
                "birth_year": {"type": "integer"},
                "death_year": {"type": "integer"},
                "spouse": {"type": "string"},
                "teacher": {"type": "string"},
                "children": {"type": "integer"},
                "nobel_prize": {"type": "boolean"},
            },
        },
        "gold": {
            "full_name": "Elena Marchetti",
            "birth_year": 1921,
            "death_year": 1999,
            "spouse": "Jonas Weller",
            "teacher": "Paul Ostrowski",
            "children": None,
            "nobel_prize": None,
        },
        "queries": ["musician who wrote scores for movies", "woman who composed an opera in the 1950s"],
    },
    {
        "id": "legal-terms",
        "title": "Terms of Service — Lumen Notes",
        "category": "legal",
        "text": (
            "Terms of Service for Lumen Notes, provided by Lumen Software Ltd.\n\n"
            "By creating an account you agree to these terms. You must be at least 16 years old to use the "
            "service. We may suspend accounts that break these terms. Our total liability to you is limited to "
            "the fees you paid in the last twelve months.\n\n"
            "These terms are governed by the laws of the Republic of Estmark. You may cancel your subscription "
            "at any time; refunds are not given for partial months. Last updated: 1 February 2025."
        ),
        "entities": [
            ("Lumen Notes", "product"),
            ("Lumen Software Ltd", "organization"),
            ("Republic of Estmark", "location"),
            ("1 February 2025", "date"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "company": {"type": "string"},
                "minimum_age": {"type": "integer"},
                "governing_law": {"type": "string"},
                "refunds_for_partial_months": {"type": "boolean"},
                "arbitration_city": {"type": "string"},
            },
        },
        "gold": {
            "company": "Lumen Software Ltd",
            "minimum_age": 16,
            "governing_law": "Republic of Estmark",
            "refunds_for_partial_months": False,
            "arbitration_city": None,
        },
        "queries": ["rules for using the note-taking app", "how old must users be to sign up"],
    },
    {
        "id": "fin-results",
        "title": "Orrin Group third-quarter results",
        "category": "financial",
        "text": (
            "Orrin Group reported revenue of 2.4 billion dollars for the third quarter, up 8 percent from a year "
            "earlier. Net profit rose to 310 million dollars. Chief executive Sara Lindgren said demand for the "
            "company's logistics software remained strong in Europe.\n\n"
            "The board approved a dividend of 0.45 dollars per share, payable on 15 November. Shares rose 3 "
            "percent in early trading on the Hallstead Stock Exchange."
        ),
        "entities": [
            ("Orrin Group", "organization"),
            ("Sara Lindgren", "person"),
            ("Europe", "location"),
            ("Hallstead Stock Exchange", "organization"),
            ("2.4 billion dollars", "money"),
            ("310 million dollars", "money"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "company": {"type": "string"},
                "ceo": {"type": "string"},
                "revenue_growth_percent": {"type": "number"},
                "dividend_per_share": {"type": "number"},
                "employees": {"type": "integer"},
            },
        },
        "gold": {
            "company": "Orrin Group",
            "ceo": "Sara Lindgren",
            "revenue_growth_percent": 8,
            "dividend_per_share": 0.45,
            "employees": None,
        },
        "queries": ["company quarterly earnings and dividend", "logistics software firm profit increase"],
    },
    {
        "id": "sci-sleep",
        "title": "Short naps improve recall in older adults",
        "category": "scientific",
        "text": (
            "Abstract. We studied whether a 20-minute afternoon nap improves word recall in adults aged 65 to 80. "
            "In a randomized trial at the University of Calder, 142 participants were assigned to a nap group or "
            "a rest group for six weeks.\n\n"
            "Results: the nap group recalled 12 percent more words in the final test than the rest group. No "
            "effect on reaction time was found. Methods and data are available from the corresponding author, "
            "Dr. Priya Raman."
        ),
        "entities": [("University of Calder", "organization"), ("Priya Raman", "person")],
        "schema": {
            "type": "object",
            "properties": {
                "participants": {"type": "integer"},
                "nap_minutes": {"type": "integer"},
                "improvement_percent": {"type": "number"},
                "institution": {"type": "string"},
                "funding_source": {"type": "string"},
            },
        },
        "gold": {
            "participants": 142,
            "nap_minutes": 20,
            "improvement_percent": 12,
            "institution": "University of Calder",
            "funding_source": None,
        },
        "queries": ["does sleeping during the day help memory in elderly people", "randomized trial on napping"],
    },
    {
        "id": "gov-permit",
        "title": "Apply for a residential parking permit",
        "category": "government",
        "text": (
            "Apply for a residential parking permit — City of Marrowfield Transport Department.\n\n"
            "Residents of controlled parking zones can apply online for a permit for one vehicle. The permit "
            "costs 85 dollars a year and is valid from the date of issue. You will need proof of address dated "
            "within the last three months and the vehicle registration document.\n\n"
            "Applications are processed within ten working days. Contact the Transport Department at the Civic "
            "Centre, 1 Market Square, if you need help."
        ),
        "entities": [
            ("City of Marrowfield", "organization"),
            ("Transport Department", "organization"),
            ("Civic Centre", "location"),
            ("1 Market Square", "location"),
        ],
        "schema": {
            "type": "object",
            "properties": {
                "permit_cost_per_year": {"type": "number"},
                "processing_working_days": {"type": "integer"},
                "vehicles_per_permit": {"type": "integer"},
                "office_address": {"type": "string"},
                "late_fee": {"type": "number"},
            },
        },
        "gold": {
            "permit_cost_per_year": 85,
            "processing_working_days": 10,
            "vehicles_per_permit": 1,
            "office_address": "1 Market Square",
            "late_fee": None,
        },
        "queries": ["how to get permission to park outside my house", "council parking permit price"],
    },
    {
        "id": "blog-garden",
        "title": "What I learned from my first vegetable garden",
        "category": "blog",
        "text": (
            "Last spring I finally dug up half of our back lawn and planted my first vegetable garden. Here is "
            "what worked and what did not.\n\n"
            "Tomatoes and courgettes grew far better than I expected, while the carrots were small and bitter "
            "because the soil was full of clay. Next year I will add compost in autumn and build two raised beds. "
            "My neighbour Hannah gave me the best tip: water in the early morning, not at night, to keep slugs "
            "away. I think I spent about 120 dollars in total, mostly on seeds and tools."
        ),
        "entities": [("Hannah", "person"), ("120 dollars", "money")],
        "schema": {
            "type": "object",
            "properties": {
                "best_crop": {"type": "string"},
                "problem_crop": {"type": "string"},
                "total_spent": {"type": "number"},
                "garden_size_m2": {"type": "number"},
            },
        },
        "gold": {"best_crop": "Tomatoes", "problem_crop": "carrots", "total_spent": 120, "garden_size_m2": None},
        "queries": ["beginner experience growing vegetables at home", "tips for keeping slugs off plants"],
    },
]

UNRELATED_QUERIES = [
    "migration patterns of humpback whales",
    "how to tune a guitar",
    "rules of cricket",
    "history of the printing press",
]
