#pragma once
#include <stdbool.h>
// Shared wlroots output timeline. Only the head may be materialized.
struct ff_point {
  struct ff_point *next;
  bool retired;
};
struct ff_order {
  struct ff_point *first, *last;
  unsigned count;
};
static inline void ff_append(struct ff_order *q, struct ff_point *p) {
  if (q->last)
    q->last->next = p;
  else
    q->first = p;
  q->last = p;
  ++q->count;
}
static inline struct ff_point *ff_pop_retired(struct ff_order *q) {
  struct ff_point *p = q->first;
  if (!p || !p->retired)
    return 0;
  q->first = p->next;
  if (!q->first)
    q->last = 0;
  --q->count;
  return p;
}
