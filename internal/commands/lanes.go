package commands

import "sync"

// Lanes runs work in the background: in order within a lane, at once across them.
type Lanes struct {
	mu      sync.Mutex
	waiting map[string][]func()
	// idle is closed once every lane is empty. Work may come while somebody waits, which a
	// sync.WaitGroup does not allow.
	idle chan struct{}
}

func (l *Lanes) Do(lane string, work func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.waiting) == 0 {
		l.waiting = map[string][]func(){}
		l.idle = make(chan struct{})
	}
	queue, running := l.waiting[lane]
	l.waiting[lane] = append(queue, work)
	if !running {
		go l.run(lane)
	}
}

// Wait returns once every lane is empty.
func (l *Lanes) Wait() {
	l.mu.Lock()
	idle := l.idle
	l.mu.Unlock()
	if idle != nil {
		<-idle
	}
}

func (l *Lanes) run(lane string) {
	for {
		l.mu.Lock()
		queue := l.waiting[lane]
		if len(queue) == 0 {
			delete(l.waiting, lane)
			if len(l.waiting) == 0 {
				close(l.idle)
			}
			l.mu.Unlock()
			return
		}
		l.waiting[lane] = queue[1:]
		l.mu.Unlock()
		queue[0]()
	}
}
