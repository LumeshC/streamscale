# Usability test: script for one person

The acceptance test of [P1-3](../p1-3-product-shell.md#not-done): five people without technical knowledge each go from
*add website* to *first report* to *the line of code*, without help. Plan 30 minutes per person.

## Before

- **People:** they use websites but do not build them. Best: they run a shop, club or practice with a website.
- **Website:** one the person owns or runs, or one of yours. StreamScale asks them to confirm that they may have it scanned.
- **Account:** make one per person with `make create-user EMAIL=tester1@example.com`, then `tester2` and so on. An account
  gets one report of a website before verification, so nobody can use another person's account.
- **Computer:** the Mac that runs StreamScale, a private browser window at `http://localhost:3000`, signed in as the tester.
- **Try it once yourself** with a spare account, and note how long the report takes for the website.

## Say this first

> Thank you for helping. We are testing the website, not you; nothing you do is wrong. Please think aloud: say what you
> are looking for and what you expect. I will not help, even if you ask, because I want to see where the page is unclear.
> You can stop at any time. I am taking notes without your name.

## Tasks

Read one task at a time. Do not use the words on the buttons.

| | Say | Done when | Give up after |
|---|---|---|---:|
| 1 | "You want this tool to look after your website. Set that up." (Give the address on paper.) | The page of the website is open | 5 min |
| 2 | "Find out what is wrong with your website." | The report is finished | 5 min, not counting the wait |
| 3 | "Tell me what you would fix first, and why." | They name something the page shows, in their own words | 5 min |
| 4 | "You want to know how many people visit your website. Get what you need for that." | They copied the line of code | 5 min |
| 5 | "What would you do with that now?" | They say it goes into the website, or to whoever looks after it | 2 min |

**Do not put the line into a real website:** on this Mac it points to `localhost` and counts nobody else.

While you watch: stay silent for at least 10 seconds when they stop. If they ask, answer "What would you do if I were not
here?" Any hint counts as help; write down what you said.

## Ask at the end

1. What is this website for, in one sentence?
2. What was the most confusing moment?
3. Was there a word you did not understand?
4. What did you expect that was not there?

## Notes (copy for each person)

Person: 1 / 2 / 3 / 4 / 5   Date:   Device:   How they use websites:

| Task | Alone / with help / gave up | Minutes | Where they stopped, what they said |
|---|---|---:|---|
| 1 Add the website | | | |
| 2 First report | | | |
| 3 What to fix first | | | |
| 4 Get the line | | | |
| 5 What to do with it | | | |

Answers at the end:

## Afterwards

- **Passed** if all five people did tasks 1, 2 and 4 alone. Tasks 3 and 5 show whether they also understood it.
- Fix first what stopped two or more people, then what stopped one person completely.
- Remove the test accounts and their data: `make delete-user EMAIL=tester1@example.com`, and so on.
- Do not write names, email addresses or recordings into this repository.
