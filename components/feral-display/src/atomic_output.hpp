#pragma once
#include "ff/json.hpp"
#include "ff/surface.hpp"
#include <functional>
#include <memory>
#include <vector>
namespace ff {
class PresentationFeedback;
class AtomicOutput {
  struct State;
  std::unique_ptr<State> state;

public:
  AtomicOutput(const char *card, int &width, int &height);
  ~AtomicOutput();
  void activate();
  void capture(const std::function<void(const DmaFrame &, const DmaFrame *,
                                        unsigned char *)> &read);
  void input(const std::function<void(const Json &)> &);
  bool sync_capable() const;
  bool available() const;
  int fd() const;
  int64_t period() const;
  int64_t wake(std::vector<int> &) const;
  void source(const std::string &, int64_t);
  bool due(int64_t target, const std::string &work);
  void dispatch(PresentationFeedback &);
  bool prepare(const Surface &, bool ui);
  bool finish_overlay();
  void submit(uint64_t serial, uint64_t swap, bool ui);
};
} // namespace ff
