#pragma once
#include <stdbool.h>
#include <stdint.h>
// Shared wlroots output timeline. Only the head may be materialized.
struct ff_point {
  struct ff_point *next;
  bool retired;
  struct wlr_drm_syncobj_timeline *timeline;
  uint64_t value;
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

// One scene output owns one increasing timeline. Adjacent retired points
// behind a live use can wait on the later point. Never cross a live use.
static inline struct ff_point *ff_take_covered(struct ff_order *q) {
  for (struct ff_point **link = &q->first; *link; link = &(*link)->next) {
    struct ff_point *p = *link;
    if (p->retired && p->next && p->next->retired &&
        p->timeline == p->next->timeline && p->value < p->next->value) {
      *link = p->next;
      --q->count;
      return p;
    }
  }
  return 0;
}
