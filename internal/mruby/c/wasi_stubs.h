#pragma once
#ifndef __ASSEMBLER__
#include <errno.h>
#include <sys/types.h>
static inline int ws_no(void) { errno = ENOSYS; return -1; }
#define fork() ((pid_t)ws_no())
#define pipe(p) ws_no()
#define dup(a) ws_no()
#define dup2(a,b) ws_no()
#define waitpid(a,b,c) ((pid_t)ws_no())
#define execl(...) ws_no()
#define execve(...) ws_no()
#define execv(...) ws_no()
#define kill(a,b) ws_no()
#define umask(m) ((mode_t)022)
#define chmod(a,b) ws_no()
#define flock(a,b) ws_no()
#define LOCK_SH 1
#define LOCK_EX 2
#define LOCK_NB 4
#define LOCK_UN 8
#define chroot(a) ws_no()
#define getpwnam(a) ((struct passwd*)0)
#define geteuid() 1000
#define getegid() 1000
#define getuid() 1000
#define WNOHANG 1
#define WIFEXITED(s) 1
#define WEXITSTATUS(s) 0
#define WIFSIGNALED(s) 0
#define WTERMSIG(s) 0
#endif
