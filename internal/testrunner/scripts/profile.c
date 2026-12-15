/* Linked into C programs that Enamisi profiles. The compiler calls the functions below around every
   function (-finstrument-functions); each thread keeps a tree of the calls it made. At exit the tree
   is written to the file named by $CHARM_PROFILE.

   Without further options a node's value is nanoseconds. With -DCHARM_HEAP it is bytes allocated and
   with -DCHARM_MUTEX nanoseconds spent waiting for mutexes. */
#define _GNU_SOURCE
#define _CRT_SECURE_NO_WARNINGS
#ifdef _WIN32
#include <windows.h>
#else
#include <time.h>
#include <unistd.h>
#endif
/* Microsoft's C library has no pthreads: there the locks of Windows itself are measured. */
#if !defined _WIN32 || defined CHARM_MUTEX && !defined _MSC_VER
#include <pthread.h>
#endif
#ifdef CHARM_MTX
#include <threads.h>
#endif
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>

#define NI __attribute__((no_instrument_function))

typedef struct node {
	struct node *parent, *kids, *next;
	void *fn;
	unsigned long long value, calls;
} node;

static node *roots;

#if defined _WIN32 && !defined _MSC_VER
/* GCC for Windows allocates its thread-local variables with malloc, which is measured here. */
typedef struct state {
	node *cur;
	unsigned long long last;
} state;
static DWORD slot = TLS_OUT_OF_INDEXES;

NI static state *mine(void)
{
	DWORD e = GetLastError(); /* the program may be about to ask for it */
	state *s;
	if (slot == TLS_OUT_OF_INDEXES)
		slot = TlsAlloc();
	s = TlsGetValue(slot);
	if (!s) {
		s = HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, sizeof *s);
		if (!s)
			abort();
		TlsSetValue(slot, s);
	}
	SetLastError(e);
	return s;
}
#define cur (mine()->cur)
#define last (mine()->last)
#else
static __thread node *cur;
static __thread unsigned long long last;
#endif

#ifdef CHARM_HEAP
void *__real_malloc(size_t);
void *__real_calloc(size_t, size_t);
void *__real_realloc(void *, size_t);
#define CALLOC __real_calloc
#else
#define CALLOC calloc
#endif

#ifdef _WIN32
#if defined CHARM_MUTEX && defined _MSC_VER
void WINAPI __real_AcquireSRWLockExclusive(SRWLOCK *);
#define LOCK __real_AcquireSRWLockExclusive
#else
#define LOCK AcquireSRWLockExclusive
#endif
#define UNLOCK ReleaseSRWLockExclusive
static SRWLOCK lock = SRWLOCK_INIT;

NI static unsigned long long now(void)
{
	static unsigned long long second;
	LARGE_INTEGER t;
	if (!second) {
		QueryPerformanceFrequency(&t);
		second = t.QuadPart;
	}
	QueryPerformanceCounter(&t);
	return t.QuadPart / second * 1000000000ULL + t.QuadPart % second * 1000000000ULL / second;
}
#else
#ifdef CHARM_MUTEX
int __real_pthread_mutex_lock(pthread_mutex_t *);
#define LOCK __real_pthread_mutex_lock
#else
#define LOCK pthread_mutex_lock
#endif
#define UNLOCK pthread_mutex_unlock
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pid_t program;

NI static unsigned long long now(void)
{
	struct timespec t;
	clock_gettime(CLOCK_MONOTONIC, &t);
	return t.tv_sec * 1000000000ULL + t.tv_nsec;
}
#endif

NI static void start(void)
{
	cur = CALLOC(1, sizeof *cur);
	if (!cur)
		abort();
	LOCK(&lock);
	cur->next = roots;
	roots = cur;
	UNLOCK(&lock);
	last = now();
}

#if !defined CHARM_HEAP && !defined CHARM_MUTEX
#define LAP() (cur->value += now() - last)
#define RESUME() (last = now())
#else
#define LAP() ((void)0)
#define RESUME() ((void)0)
#endif

NI void __cyg_profile_func_enter(void *fn, void *site)
{
	node *k;
	(void)site;
	if (!cur)
		start();
	LAP();
	for (k = cur->kids; k && k->fn != fn; k = k->next)
		;
	if (!k) {
		k = CALLOC(1, sizeof *k);
		if (!k)
			abort();
		k->fn = fn;
		k->parent = cur;
		k->next = cur->kids;
		cur->kids = k;
	}
	k->calls++;
	cur = k;
	RESUME();
}

NI void __cyg_profile_func_exit(void *fn, void *site)
{
	node *n;
	(void)site;
	if (!cur)
		return;
	LAP();
	for (n = cur; n->parent && n->fn != fn; n = n->parent) /* longjmp skips exits */
		;
	if (n->parent)
		cur = n->parent;
	RESUME();
}

#ifdef CHARM_HEAP
NI static void allocated(size_t n)
{
	if (!cur)
		start();
	cur->value += n;
}
NI void *__wrap_malloc(size_t n)
{
	allocated(n);
	return __real_malloc(n);
}
NI void *__wrap_calloc(size_t n, size_t size)
{
	allocated(n * size);
	return __real_calloc(n, size);
}
NI void *__wrap_realloc(void *p, size_t n)
{
	allocated(n);
	return __real_realloc(p, n);
}
#endif

#if defined CHARM_MUTEX && defined _MSC_VER
/* Each takes a lock, at once if it is free, and else tells how long it had to wait. */
#define WAITING(name, type, try)        \
	void WINAPI __real_##name(type *);   \
	NI void WINAPI __wrap_##name(type *m) \
	{                                     \
		unsigned long long t;             \
		if (try(m))                       \
			return;                       \
		if (!cur)                         \
			start();                      \
		t = now();                        \
		__real_##name(m);                 \
		cur->value += now() - t;          \
	}
WAITING(EnterCriticalSection, CRITICAL_SECTION, TryEnterCriticalSection)
WAITING(AcquireSRWLockExclusive, SRWLOCK, TryAcquireSRWLockExclusive)
WAITING(AcquireSRWLockShared, SRWLOCK, TryAcquireSRWLockShared)
#elif defined CHARM_MUTEX
NI int __wrap_pthread_mutex_lock(pthread_mutex_t *m)
{
	unsigned long long t;
	int r = pthread_mutex_trylock(m);
	if (r == 0)
		return r;
	if (!cur)
		start();
	t = now();
	r = __real_pthread_mutex_lock(m);
	cur->value += now() - t;
	return r;
}
#endif

#ifdef CHARM_MTX
int __real_mtx_lock(mtx_t *);
NI int __wrap_mtx_lock(mtx_t *m)
{
	unsigned long long t;
	int r = mtx_trylock(m);
	if (r != thrd_busy)
		return r;
	if (!cur)
		start();
	t = now();
	r = __real_mtx_lock(m);
	cur->value += now() - t;
	return r;
}
#endif

#ifdef _MSC_VER
/* Microsoft's linker finds no __real_ function that nothing uses by its own name. */
NI void charm_profile_uses(void *volatile *p)
{
#ifdef CHARM_HEAP
	*p = (void *)malloc, *p = (void *)calloc, *p = (void *)realloc;
#elif defined CHARM_MUTEX
	*p = (void *)EnterCriticalSection, *p = (void *)AcquireSRWLockExclusive, *p = (void *)AcquireSRWLockShared;
#endif
	(void)p;
}
#endif

NI static void dump(FILE *f, node *n, int parent, int *count)
{
	node *k;
	int me = (*count)++;
	fprintf(f, "%d %llx %llu %llu\n", parent, (unsigned long long)(uintptr_t)n->fn, n->value, n->calls);
	for (k = n->kids; k; k = k->next)
		dump(f, k, me, count);
}

/* Not static: its address in the file and in memory tell where the program was loaded. */
void charm_profile_end(void);

NI __attribute__((constructor)) static void begin(void)
{
#ifdef _WIN32
	atexit(charm_profile_end); /* the destructors are called when no file can be written any more */
#else
	program = getpid();
#endif
}

#ifdef _WIN32
#define OPEN() _wfopen(_wgetenv(L"CHARM_PROFILE"), L"wb")
NI
#else
#define OPEN() fopen(getenv("CHARM_PROFILE"), "w")
NI __attribute__((destructor))
#endif
void charm_profile_end(void)
{
	FILE *f;
	node *n;
	int count = 0;
	if (!getenv("CHARM_PROFILE"))
		return;
#ifndef _WIN32
	if (getpid() != program)
		return;
#endif
	if (cur)
		LAP();
	f = OPEN();
	if (!f)
		return;
	fprintf(f, "%llx\n", (unsigned long long)(uintptr_t)&charm_profile_end);
	for (n = roots; n; n = n->next)
		dump(f, n, -1, &count);
	fclose(f);
}
