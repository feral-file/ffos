#include "ff/gamepad_events.hpp"

#include <fcntl.h>
#include <linux/netlink.h>
#include <sys/prctl.h>
#include <sys/socket.h>
#include <unistd.h>
#include <algorithm>
#include <cerrno>
#include <csignal>
#include <cstdio>
#include <cstring>

namespace {
// The multicast group udevd sends on after its rules ran, so a node already
// has its final permissions when the event arrives. (Group 1 is the kernel's.)
constexpr unsigned udev_group = 2;

int uevent_socket(unsigned groups) {
  int fd = socket(AF_NETLINK, SOCK_RAW | SOCK_CLOEXEC, NETLINK_KOBJECT_UEVENT);
  sockaddr_nl address{};
  address.nl_family = AF_NETLINK;
  address.nl_groups = groups;
  if (fd >= 0 && bind(fd, reinterpret_cast<sockaddr*>(&address), sizeof(address)) != 0) {
    close(fd);
    return -1;
  }
  return fd;
}

// One byte that carries one descriptor.
struct Handover {
  char byte = 0;
  iovec data{&byte, 1};
  alignas(cmsghdr) char control[CMSG_SPACE(sizeof(int))] = {};
  msghdr message{};
  Handover() {
    message.msg_iov = &data;
    message.msg_iovlen = 1;
    message.msg_control = control;
    message.msg_controllen = sizeof(control);
  }
};

int receive_socket(int channel) {
  Handover in;
  ssize_t size;
  do size = recvmsg(channel, &in.message, MSG_CMSG_CLOEXEC); while (size < 0 && errno == EINTR);
  const auto* header = size == 1 ? CMSG_FIRSTHDR(&in.message) : nullptr;
  if (!header || header->cmsg_level != SOL_SOCKET || header->cmsg_type != SCM_RIGHTS ||
      header->cmsg_len != CMSG_LEN(sizeof(int))) return -1;
  int fd;
  std::memcpy(&fd, CMSG_DATA(header), sizeof(fd));
  return fd;
}

[[noreturn]] void relay(int events, int channel) {
  // Drop everything else inherited. The player reads the end of a worker from
  // its control pipes, and a cache lease must end with its worker.
  const auto [low, high] = std::minmax(events, channel);
  if (low > 3) close_range(3, low - 1, 0);
  if (high > low + 1) close_range(low + 1, high - 1, 0);
  close_range(high + 1, ~0U, 0);
  const int worker = receive_socket(channel);
  if (worker < 0) _exit(0);
  close(channel);
  sockaddr_nl everyone{};
  everyone.nl_family = AF_NETLINK;
  everyone.nl_groups = udev_group;
  static char buffer[65536];
  for (;;) {
    const auto size = recv(events, buffer, sizeof(buffer), 0);
    if (size < 0 && errno != EINTR && errno != ENOBUFS) _exit(1);
    // Nobody listens until the work first uses the Gamepad API, and Chromium
    // lists the connected pads itself then: a failed send loses nothing.
    if (size > 0 && ff::gamepad_event({buffer, static_cast<size_t>(size)}))
      sendto(worker, buffer, size, 0, reinterpret_cast<sockaddr*>(&everyone), sizeof(everyone));
  }
}
}

int ff::start_gamepad_relay() {
  int channel[2];
  if (socketpair(AF_UNIX, SOCK_SEQPACKET | SOCK_CLOEXEC, 0, channel) != 0) {
    std::perror("Gamepad relay");
    return -1;
  }
  // Subscribed before the worker exists, so no event falls in between.
  const int events = uevent_socket(udev_group);
  const pid_t launcher = getpid();
  const pid_t pid = events < 0 ? -1 : fork();
  if (pid == 0) {
    prctl(PR_SET_PDEATHSIG, SIGKILL);
    if (getppid() != launcher) _exit(0);
    close(channel[1]);
    relay(events, channel[0]);
  }
  if (pid < 0) std::perror("Gamepad relay");
  if (events >= 0) close(events);
  close(channel[0]);
  // Inheritable, and clear of the descriptors the player, the broker (9) and
  // its helpers assign by number.
  const int inherited = pid < 0 ? -1 : fcntl(channel[1], F_DUPFD, 32);
  close(channel[1]);
  return inherited;
}

void ff::join_gamepad_relay(int channel) {
  const int fd = uevent_socket(0);
  if (fd >= 0) {
    Handover out;
    auto* header = CMSG_FIRSTHDR(&out.message);
    header->cmsg_level = SOL_SOCKET;
    header->cmsg_type = SCM_RIGHTS;
    header->cmsg_len = CMSG_LEN(sizeof(int));
    std::memcpy(CMSG_DATA(header), &fd, sizeof(fd));
    if (sendmsg(channel, &out.message, MSG_NOSIGNAL) != 1) std::perror("Gamepad events");
    close(fd);
  }
  close(channel);
}
