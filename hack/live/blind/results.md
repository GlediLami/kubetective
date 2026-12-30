# Blind test, first run

Version 1.5.2, 31 incidents, graded with the rules in [answers.md](answers.md), before any fix.

| grade | count | incidents |
|---|---|---|
| right | 8 | 4, 21, 22, 23, 25, 26, and the controls 29, 31 |
| partly | 16 | 1, 6, 8, 9, 10, 11, 12, 13, 14, 17, 18, 19, 24, 27, 28, 30 |
| wrong | 7 | 2, 3, 5, 7, 15, 16, 20 (all: nothing found) |

"Partly" is mostly one of two habits: a crash loop that does not say what the log says, and a
pending pod whose cause is the raw scheduler message.

In 1, two pods of the StatefulSet crashed instead of one. The cause is the same.

# After the fixes, no longer blind

With the code of 1.6 all 31 are right. The rules were written with these incidents in view, so this
only shows that the bugs are gone. The [second set](second/results.md) is the test that counts.
