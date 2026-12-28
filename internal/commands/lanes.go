package commands

import "sync"

// Lanes runs work in the background: in order within a lane, at once across them.
type Lanes struct {
	mu      sync.Mutex
	waiting map[string][]func()
	busy    sync.WaitGroup
}

func (l *Lanes) Do(lane string, work func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting == nil {
		l.waiting = map[string][]func(){}
	}
	queue, running := l.waiting[lane]
	l.waiting[lane] = append(queue, work)
	if !running {
		l.busy.Add(1)
		go l.run(lane)
	}
}

// Wait returns once every lane is empty.
func (l *Lanes) Wait() { l.busy.Wait() }

func (l *Lanes) run(lane string) {
	defer l.busy.Done()
	for {
		l.mu.Lock()
		queue := l.waiting[lane]
		if len(queue) == 0 {
			delete(l.waiting, lane)
			l.mu.Unlock()
			return
		}
		l.waiting[lane] = queue[1:]
		l.mu.Unlock()
		queue[0]()
	}
}
